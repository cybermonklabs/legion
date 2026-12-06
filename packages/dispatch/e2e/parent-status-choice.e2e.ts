/** @stack real each question is the server's dry run of a status change, which the row holds
 *  against its own call of that dry run, and each choice is read back from the issues the server
 *  wrote */
import type { StatusChangeInput } from "../web/src/api/types";
import { WAY_OUT_LABELS } from "../web/src/features/issue/parent-status/ParentStatusDialog";
import { statusText } from "../web/src/features/project/board-model";
import { boardPlaceWrite, placeNotKeptMessage } from "../web/src/features/project/board-place";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  KEPT_SEND_RESUME_MS,
  type KeptState,
  type KeptWrite,
} from "../web/src/features/writes/write-storage";
import { STOPPED_WRITE_WORDS } from "../web/src/features/writes/write-words";
import { changeIssueStatus, createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag } from "./board-drag";
import { listTrigger, pickFromList } from "./filters";
import { answerTo, type KeyedWrite, pendingWrites, watchWrites } from "./keyed-writes";
import { isLiveSocketUrl } from "./live-socket-watch";
import { goOffline, stopOfflineWrite } from "./offline-writes";
import { runPast } from "./page-clock";
import {
  boardDropLeftOut,
  choiceLabel,
  copyTab,
  dropIntoBacklogLeftOut,
  entryLine,
  expectQuestion,
  type HeldChange,
  holdChosenChange,
  holdDryRun,
  isStatusChange,
  laneDropLeftOut,
  leaveBoardForInbox,
  madeChanges,
  openBoard,
  openSilentSignOutTab,
  parentRanksFirst,
  placeBodies,
  question,
  reloadAsIfPressedEarlier,
  reloadIntoAnOlderBuild,
  type SilentSignOutTab,
  seedLoneCard,
  seedLoneCardBeforeTree,
  seedTree,
  sorted,
  standing,
  withoutBeforeUnload,
} from "./parent-status";
import { holdIssuePatches, listRead, logReads, readAnsweredSince, stopTrying } from "./pick-writes";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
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
    // The issue page's Status is the shared single pick (INFRA-3135's R3), whose trigger carries
    // the status it shows in `data-issue-status`; its options are named as `statusText` names them.
    const statusPick = page.locator("[data-issue-status]");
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
    await pickFromList(statusPick, statusText("backlog"));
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
    await expect(statusPick).toHaveAttribute("data-issue-status", "backlog");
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
    await pickFromList(statusPick, statusText("in_progress"));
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

// When the reader closes the parent-status question while its chosen change is out, the change
// goes on and the drop's place is given up (`givePlaceUp`, board-moves.ts): once the change
// lands, the lists are read again, no place PATCH goes out, the card keeps the priority Dispatch
// holds for it and is drawn in that priority's lane, and the board's error line says the place
// was not kept (`placeNotKeptMessage`). Here the reader drags a parent's card from the No
// priority lane into the P0 lane's Backlog, chooses Move them with it, and presses Escape while
// that change is held at the route; then the change lands. The empty `placeBodies(patches)`
// assertion, the No priority lane card assertion and the priority assertion fail where the board
// sends a place PATCH carrying the dropped lane's priority once the change lands; the error-line
// assertion fails where the board drops the place without saying so, and where it places the card
// late with nothing said.
// SLOW(>=2s): seeds a tree and a P0 anchor, loads the board with its lanes, drags a card between
// them, and waits for the held change to land.
test("parent-status-choice: a lane drop whose question closed while its chosen change was out keeps its own priority once the change lands, writes no place, and the board says the place was not kept", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const { change, patches, tree } = await laneDropLeftOut(page, "Lane");
    const parent = tree.parent.key;

    // The change the closed question left out lands, and the board gives up the drop's place.
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board did not say that the drop's place was not kept"
    ).toHaveText(placeNotKeptMessage(parent, "landed"));
    expect(
      placeBodies(patches),
      "a place PATCH of the card went out after its question closed"
    ).toEqual([]);
    await expect(
      page
        .getByRole("region", { name: "No priority lane" })
        .getByRole("region", { name: "Backlog", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      "the card was not drawn in its own priority's lane after the change landed"
    ).toBeVisible();
    expect(
      (await getIssue(parent)).priority,
      "the parent did not keep the priority it had before the drop"
    ).toBe(tree.parent.priority);
  } finally {
    await context.close();
  }
});

// A drop's chosen change the reader stops while the board is drawn may have been made, so what it
// came to is not known: the board says so in the stop note (`givePlaceUp`, board-moves.ts), and
// the mark of the drop's given-up place (`boardPlaceWrite`, board-place.ts), told nothing that
// settles the change, says on the board's line after that note that the place was not kept, in
// words that do not say the change landed (`placeNotKeptMessage`'s "not landed"). Here the page's
// clock is installed before the board loads; the reader drops a parent's card into Backlog on the
// flat board, chooses Move them with it and presses Escape while the change is held at the route;
// past the send deadline (`SEND_DEADLINE_MS`) on the page's own clock the shell's Pending changes
// offers Stop trying for the change, and the reader presses it. The not-landed assertion fails
// where the mark takes the stop for an end it knows and says nothing, so the board's alert holds
// the stop note alone; the stop-note assertion fails where the mark's words take the place of the
// note on the board's one line; the landed-words assertion fails where the mark says that a
// stopped change landed; and the status assertion holds the row to a change Dispatch never had.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs, and a jump of the page's clock past the send deadline.
test("parent-status-choice: a drop whose chosen change the reader stops while the board is drawn says the place was not kept beside the stopped change's note", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Stopped drawn");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.clock.install();
    // The chosen change, which is no dry run, waits at the route, and never reaches Dispatch.
    await holdChosenChange(page, parent);
    await openBoard(page, false);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page
        .getByRole("region", { name: "In progress", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );

    // Past the send deadline the change is late, and the shell's Pending changes offers Stop
    // trying for it with the board still drawn; the reader presses it, and it goes.
    await runPast(page, SEND_DEADLINE_MS + 1);
    const stop = stopTrying(page, `${parent} set to ${statusText("backlog")}`);
    await expect(stop).toBeVisible();
    await stop.click();
    await expect(stop).toHaveCount(0);

    const line = page.getByRole("region", { name: "Project board" }).getByRole("alert");
    await expect(
      line,
      "the board did not say that the stopped change may have been made"
    ).toContainText(
      `${STOPPED_WRITE_WORDS.before}this status change${STOPPED_WRITE_WORDS.between}`
    );
    await expect(
      line,
      "the board said nothing of the place of a change the reader stopped"
    ).toContainText(placeNotKeptMessage(parent, "not landed"));
    await expect(
      page.getByText(placeNotKeptMessage(parent, "landed")),
      "a line said that the change the reader stopped landed"
    ).toHaveCount(0);
    // Dispatch never had the change.
    expect(await standing(Object.keys(tree.seeded))).toEqual(tree.seeded);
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

/** Ends `page`'s session and signs `signInAs` in from another tab, as a lapse does. `lapse` lets
 *  a write the page has out answer 401 while `whoami` answers 401 too, so the page asks who is
 *  signed in, finds no one and empties its cache for the sign-in page (`AuthGate`, app.tsx),
 *  keeping the person's writes; then a second tab of the same browser loads, signed in as
 *  `signInAs`, which tells this one to ask again, and the page's shell comes back for them. */
async function lapseThenSignIn(
  page: Page,
  context: BrowserContext,
  lapse: () => void,
  signInAs: string
) {
  await page.route("**/auth/whoami", (route) =>
    route.fulfill({ json: { error: "sign in again" }, status: 401 })
  );
  lapse();
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
  await page.unroute("**/auth/whoami");
  await signIn(context, signInAs);
  const other = await context.newPage();
  await other.goto("/");
  await expect(other.getByText(`Signed in as ${signInAs}`)).toBeVisible();
  await expect(page.getByText(`Signed in as ${signInAs}`)).toBeVisible();
  await other.close();
}

/** Holds the first `method` request to `url` the page makes, answers it 401 once `answer` is
 *  called, and lets every later one through: a write that meets a lapsed session, and goes again
 *  once the person is signed in. Answers how many have been sent. */
async function answerUnauthorizedOnce(
  page: Page,
  url: string,
  method: string
): Promise<{ answer: () => void; sent: () => number }> {
  const answered = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(url, async (route) => {
    const request = route.request();
    if (request.method() !== method) return route.fallback();
    sent += 1;
    if (sent > 1) return route.fallback();
    await answered.promise;
    await route.fulfill({ json: { code: "UNAUTHORIZED", error: "sign in again" }, status: 401 });
  });
  return { answer: () => answered.resolve(), sent: () => sent };
}

// A turn of the board's scope runs only while the person who pressed its move is the one signed
// in (`check`, board-moves.ts): a checked move queued behind another card's move whose turn comes
// after that person's session lapsed and someone else signed in in the same tab runs nothing
// under the other person's login. Here alice moves a lone card whose PATCH answers 401 once
// whoami does too, which holds the board's scope; alice then drops a parent's card into Backlog,
// whose checked move queues behind it; her session lapses and bob signs in from a second tab,
// which drops alice's held write and brings the checked move to its turn under bob; then bob
// presses Board and moves the lone card, whose PATCH goes in the board's scope after the checked
// move's turn, and it lands. The `parentPosts` assertion fails where `check` does not guard its
// turn by the login read at the press: the queued checked move runs under bob's login and sends
// its dry-run status-change request (and, without a login guard on `placed`, writes under bob's
// login too).
// SLOW(>=2s): a seeded tree of four issues and a lone card, a load of the board, three whole-card
// drags, a lapse of the session and another person's sign-in from a second tab.
test("parent-status-choice: a checked move whose turn comes after another person signed in writes nothing under their login", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Checked login");
  const lone = await seedLoneCard();
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const parentPosts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${parent}/status-change`,
      isStatusChange
    );
    const parentPatches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
    await openBoard(page, false);
    const loneMove = await answerUnauthorizedOnce(page, `**/api/v1/issues/${lone.key}`, "PATCH");
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone.key}"]`),
      page.getByRole("region", { name: "In progress", exact: true })
    );
    await expect.poll(() => loneMove.sent()).toBe(1);
    // Alice drops the parent's card while the lone card's PATCH holds the board's scope, so the
    // checked move queues behind it.
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${parent}"]`),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    expect(parentPosts).toEqual([]);
    expect(parentPatches).toEqual([]);

    await lapseThenSignIn(page, context, loneMove.answer, "bob");
    // Bob's own move of the lone card goes in the board's scope behind the checked move's turn,
    // so once it has landed that turn has come and gone. His page opens on his own view, the List
    // (`project.issue-view`).
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone.key}"]`),
      page.getByRole("region", { name: "Testing", exact: true })
    );
    await expect
      .poll(async () => (await getIssue(lone.key)).status, { timeout: 30_000 })
      .toBe("testing");
    expect(
      parentPosts,
      "alice's queued checked move sent a status-change request under bob's login"
    ).toEqual([]);
    expect(parentPatches, "alice's queued checked move sent a PATCH under bob's login").toEqual([]);
    expect(
      (await getIssue(parent)).status,
      "alice's queued checked move changed the parent's status under bob's login"
    ).toBe("in_progress");
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: new RegExp(`\\b${parent}\\b`) }),
      "alice's queued checked move appeared in bob's Pending changes"
    ).toHaveCount(0);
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
    // The board draws the second move at once, and its PATCH waits behind the first.
    await expect(inProgress.locator(`[data-board-card="${second.key}"]`)).toBeVisible();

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

/** Holds `page` to what a drop of `parent` whose place was given up proves once its chosen
 *  change landed: the shell's Pending changes says, in the board's words, that the place was not
 *  kept, with Discard and no Retry, and no place PATCH of the card went out (`patches`). `when`
 *  says, in the assertion messages, when each was due: the line (`line`), and the place PATCH
 *  that must not go (`patch`). */
async function expectPlaceNotKept(
  page: Page,
  parent: string,
  patches: readonly KeyedWrite<unknown>[],
  when: { readonly line: string; readonly patch: string }
): Promise<void> {
  const said = placeNotKeptMessage(parent, "landed");
  const line = pendingWrites(page).getByRole("listitem").filter({ hasText: said });
  await expect(
    line,
    `the shell's Pending changes says nothing of the given-up place ${when.line}`
  ).toContainText(`Not saved: ${parent} moved on the board — ${said}`);
  await expect(line.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
  await expect(
    line.getByRole("button", { exact: true, name: "Retry" }),
    "the given-up place offered a Retry that cannot succeed"
  ).toHaveCount(0);
  expect(placeBodies(patches), `a place PATCH of the card went out ${when.patch}`).toEqual([]);
}

// Once the reader has left the board, nothing of it is drawn to say that a drop's place was not
// kept, so the place's mark, made as the question closed (`markGivenUp`, board-moves.ts;
// `boardPlaceWrite`, board-place.ts), is the shell's Pending changes' to show once the change has
// landed, with Discard and no Retry, since a Retry would be refused the same way. Here the reader
// drops a parent's card into Backlog on the flat board, chooses Move them with it and presses
// Escape while the change is held at the route; leaves the board for the Inbox; and lets the
// change land. The Pending changes line assertion fails where the question's close makes no mark,
// or where the mark keeps its refusal inline once the board has gone; the Retry assertion fails
// where `boardPlaceWrite` offers a Retry that cannot succeed; and the `placeBodies(patches)`
// assertion fails where a place PATCH is sent once the change lands after the question closed.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs, a page change and the held change's landing.
test("parent-status-choice: a drop whose question closed while its chosen change was out is said in the shell's Pending changes as not kept once the change lands, with Discard and no Retry, and writes no place", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Not kept gone");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    const patches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
    await openBoard(page, false);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page
        .getByRole("region", { name: "In progress", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await leaveBoardForInbox(page);
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");

    await expectPlaceNotKept(page, parent, patches, {
      line: "once the board had gone",
      patch: "after its question closed",
    });
  } finally {
    await context.close();
  }
});

// A drop whose parent-status question stays open until its chosen change lands still places the
// card at the drop (`placeAfterChange`, board-moves.ts), sending a PATCH of its rank once the
// change has moved the children into the column. Here a lone card is seeded in Backlog first so
// it ranks before the tree, whose parent is in Todo; the reader drops the parent onto the top of
// the lone card (the head of Backlog), chooses Move them with it, and leaves the question open
// while the change is held; then the change lands and the question closes by itself. The rank
// assertion, read again until the place has landed, fails where an open question sends no place
// PATCH once its chosen change lands, and where the parent is not placed before the lone card and
// each child Move them with it moved into Backlog. The Pending changes assertion fails where a
// drop whose question never closed with its change out says the place was not kept although the
// board placed the card: the place's mark (`boardPlaceWrite`, board-place.ts) is made only as the
// question closes while its change is out, and this one closed as the change landed.
// SLOW(>=2s): a seeded lone card and tree of four issues, a load of the board, a whole-card drag,
// the question's dry runs, the held change's landing and the place PATCH.
test("parent-status-choice: a drop whose question stays open until its chosen change lands is placed at the drop", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const seed = await seedLoneCardBeforeTree("Open drop");
  const { lone, tree } = seed;
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    await expect(backlog.getByRole("article")).toHaveCount(2);
    // A drop in the top of a card goes above it: over the lone card, at the head of Backlog.
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${parent}"]`),
      backlog.getByRole("article", { name: `${lone.key} ${lone.title}` }),
      4
    );
    const shelving = question(page, parent, "backlog");
    await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();

    change.land();
    await expect(shelving).toHaveCount(0);
    await expect
      .poll(async () => (await getIssue(parent)).status, { timeout: 15_000 })
      .toBe("backlog");
    // The place PATCH follows the landing, so the ranks are read again until it has landed.
    await expect
      .poll(() => parentRanksFirst(seed), {
        message:
          "the parent was not placed before the lone card and its moved children at the head of Backlog",
        timeout: 15_000,
      })
      .toBe(true);
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: new RegExp(`\\b${parent}\\b`) }),
      "a not-kept line was said for a drop whose place was written"
    ).toHaveCount(0);
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert")
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// Every board move's PATCH checks the login read at the press before building its request, not
// only a move queued at the start of its turn (`placed`, `PressedByAnother`, board-moves.ts).
// Here alice drags a child in Todo (whose parent is in work) to In progress, a move the rule
// allows; its dry run goes to Dispatch under her session, and Dispatch's answer is held at the
// route (`holdDryRun`); while it is held, bob signs in from a second tab with no 401 so this tab
// switches to bob while keeping its cached lists; then the answer reaches the page, and bob moves
// a lone card in the board's scope so alice's checked move has settled. The `patches` assertion
// fails where the move's PATCH step reads the login when it builds the request rather than at
// the press: the PATCH goes out under bob's login, and the child's status assertion fails where
// Dispatch takes it.
// SLOW(>=2s): a seeded tree of four issues and a lone card, a load of the board, two whole-card
// drags, a held dry run and another person's sign-in from a second tab.
test("parent-status-choice: a checked move whose dry run answers after another person signed in writes nothing under their login", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Dry run login");
  const lone = await seedLoneCard();
  const child = tree.working.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const dryRun = await holdDryRun(page, child);
    const patches = watchWrites(page, "PATCH", `/api/v1/issues/${child}`);
    await openBoard(page, false);
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${child}"]`),
      page.getByRole("region", { name: "In progress", exact: true })
    );
    await dryRun.held;

    // Bob signs in from a second tab with no 401: this tab asks who is signed in again, switches
    // to bob, and keeps its cached lists.
    await signIn(context, "bob");
    const other = await context.newPage();
    await other.goto("/");
    await expect(other.getByText("Signed in as bob")).toBeVisible();
    await expect(page.getByText("Signed in as bob")).toBeVisible();
    await other.close();

    const dryRunAnswered = answerTo(page, "POST", `/api/v1/issues/${child}/status-change`);
    dryRun.land();
    expect((await dryRunAnswered).ok()).toBe(true);

    // Bob's own move of the lone card goes in the board's scope after alice's checked move, so
    // once it has landed that checked move has settled. His page opens on his own view, the List
    // (`project.issue-view`).
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${lone.key}"]`),
      page.getByRole("region", { name: "Testing", exact: true })
    );
    await expect
      .poll(async () => (await getIssue(lone.key)).status, { timeout: 30_000 })
      .toBe("testing");
    expect(
      patches,
      "alice's checked move sent a PATCH under bob's login after its dry run answered"
    ).toEqual([]);
    expect(
      (await getIssue(child)).status,
      "alice's checked move changed the child's status under bob's login"
    ).toBe("todo");
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: new RegExp(`\\b${child}\\b`) }),
      "alice's checked move appeared in bob's Pending changes"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

/** What a row of `landTakenUpAfterReload` holds the page to once its reload has drawn the
 *  parent's card again: the page, the parent, its chosen change held at the route, and the status
 *  changes (`posts`) and PATCHes (`patches`) of the parent the page sent. */
interface TakenUpAfterReload {
  readonly change: HeldChange;
  readonly page: Page;
  readonly parent: string;
  readonly patches: readonly KeyedWrite<unknown>[];
  readonly posts: readonly KeyedWrite<StatusChangeInput>[];
}

/**
 * The steps the seven rows below share, which differ in what the reader does with the question
 * once its chosen change is out (`atReload`), in the reload (`reload`) and in what the row then
 * proves (`check`). Seeds the tree `name`, holds the parent's chosen change at the route
 * (`holdChosenChange`) and opens the board without its lanes; drags the parent's card from In
 * progress into Backlog and chooses Move them with it, which puts the change out; closes the
 * question with Escape (`dropIntoBacklogLeftOut`), or leaves it open while it says Saving…;
 * reloads the page with that change held, waits for the board to draw the card again where
 * Dispatch holds it, since the change has not landed, and hands the page to `check`. `beforeLoad`,
 * where a row gives one, sets the page up before its first load, as `withoutBeforeUnload` does.
 */
async function landTakenUpAfterReload(
  browser: Browser,
  name: string,
  atReload: "closed" | "open",
  reload: (page: Page) => Promise<unknown>,
  check: (taken: TakenUpAfterReload) => Promise<void>,
  beforeLoad?: (page: Page) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree(name);
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    await beforeLoad?.(page);
    const change = await holdChosenChange(page, parent);
    const posts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${parent}/status-change`,
      isStatusChange
    );
    const patches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
    await openBoard(page, false);
    const card = page
      .getByRole("region", { name: "In progress", exact: true })
      .getByRole("article", { name: `${parent} ${tree.parent.title}` });
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    if (atReload === "closed") {
      await dropIntoBacklogLeftOut(page, parent, card, backlog);
    } else {
      await mouseDrag(page, card, backlog);
      const shelving = question(page, parent, "backlog");
      await shelving
        .getByRole("button", { name: choiceLabel.include_children, exact: true })
        .click();
      await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    }
    // The route holds every chosen change until the row lets them go, so each the page sends is
    // one held there: here the first, which the reload cancels.
    await expect.poll(() => madeChanges(posts).length).toBe(1);

    // The page the reload brings up draws the card where Dispatch holds it, since the change has
    // not landed, and takes the kept change up again: the second chosen change.
    await reload(page);
    await expect(card).toBeVisible();
    await check({ change, page, parent, patches, posts });
  } finally {
    await context.close();
  }
}

/** What the two rows whose reload brings up this build prove: the write store made the kept
 *  change again (`Writes.resume`), held at the route as the first was; once it lands, the shell's
 *  Pending changes says the place was not kept, and no place PATCH goes out
 *  (`expectPlaceNotKept`). */
async function saidNotKeptOnceLanded({
  change,
  page,
  parent,
  patches,
  posts,
}: TakenUpAfterReload): Promise<void> {
  await expect.poll(() => madeChanges(posts).length).toBe(2);
  change.land();
  await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");

  const landed = "once the change a reload took up landed";
  await expectPlaceNotKept(page, parent, patches, { line: landed, patch: landed });
}

// A drop whose question closed while its chosen status change was out gives its place up, and the
// place's mark (`boardPlaceWrite`, board-place.ts), made as the question closed, is kept with the
// change for a reload, which takes both up again, the mark behind the change on the card's line:
// once the change lands, the shell's Pending changes says, in the board's words, that the place
// was not kept, with Discard and no Retry, and no place PATCH goes out. Here the reader drops a
// parent's card into Backlog on the flat board, chooses Move them with it and presses Escape
// while the change is held at the route; the page reloads before the change lands, draws the
// board again, and the write store makes the change again (`Writes.resume`), held at the route as
// well; then it lands. The Pending changes line assertion fails where the resumed change lands
// with nothing said: where only the board's landing callback makes the notice, and the reload has
// taken that callback away with the page.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a reload with the chosen change held at the route, and its landing.
test("parent-status-choice: a drop whose question closed while its chosen change was out is said in the shell's Pending changes as not kept once the change, taken up again after a reload, lands", async ({
  browser,
}) => {
  await landTakenUpAfterReload(
    browser,
    "Not kept reload closed",
    "closed",
    (page) => page.reload(),
    saidNotKeptOnceLanded
  );
});

// The same where the question is still open when the page reloads: the page's unload closes it
// while its change is out, which makes the place's mark and keeps it before the page goes
// (`pagehide`, useParentStatusMove.ts), and the resumed change lands with no move of the board
// left to place the card, so the mark says in the shell's Pending changes that the place was not
// kept, with Discard and no Retry, and no place PATCH goes out. Here the reader drops a parent's
// card into Backlog on the flat board, chooses Move them with it and leaves the question open
// while it says Saving… over the change held at the route; the page reloads before the change
// lands, draws the board again, and the write store makes the change again (`Writes.resume`),
// held at the route as well; then it lands. The Pending changes line assertion fails where the
// resumed change lands with nothing said: where only the board's landing callback makes the
// notice, an open question's move would have placed the card at the drop (`placeAfterChange`),
// and no move of the board outlives the reload. It carries `@webkit` for the clause of the
// `webkit` project on whether the engine fires `pagehide` on a reload (e2e/README.md, "The
// Playwright configuration"), which the mark is made on: WebKit on iOS may not fire
// `beforeunload`. Every engine this suite runs fires `beforeunload` on a reload, so the row
// makes the page behave as one that does not, from its first load on (`withoutBeforeUnload`): a
// mark hung on `beforeunload` alone is then never made, and the Pending changes line assertion
// fails in each engine.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a reload with the chosen change held at the route, and its landing.
test("parent-status-choice: a drop whose question was still open when the page reloaded is said in the shell's Pending changes as not kept once its chosen change, taken up again after the reload, lands @webkit", async ({
  browser,
}) => {
  await landTakenUpAfterReload(
    browser,
    "Not kept reload open",
    "open",
    (page) => page.reload(),
    saidNotKeptOnceLanded,
    withoutBeforeUnload
  );
});

// While a rollout or a rollback serves two builds, a reload can land on a build of the page that
// knows only plain writes, and such a build drops a kept write of a kind it does not know unmade
// (`Writes.resume`). A drop's chosen status change is a plain write, which every build makes
// again, and only the place's mark (`boardPlaceWrite`, board-place.ts) is a kind of its own, so
// the change survives that reload and lands, and only the mark's words are lost. Here the reader
// drops a parent's card into Backlog on the flat board, chooses Move them with it and presses
// Escape while the change is held at the route, which makes the mark; the page reloads into a
// build that knows only plain writes (`"write"`), which the row makes of the reload by renaming
// every kept write of another kind to a kind no build knows as the load begins
// (`reloadIntoAnOlderBuild`); the load draws the board again and makes the change again; the route
// lets it through, and it lands. The status assertion fails where the chosen change is a kind of
// its own that such a build drops unmade along with the mark, so that nothing goes again; the
// count of chosen changes sent after it says that the change that landed is the one the reload
// took up.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a reload with the chosen change held at the route, and its landing.
test("parent-status-choice: a drop whose chosen change is out when the page reloads into a build that does not know the not-kept mark's kind still makes the change", async ({
  browser,
}) => {
  await landTakenUpAfterReload(
    browser,
    "Older build",
    "closed",
    reloadIntoAnOlderBuild,
    async ({ change, parent, posts }) => {
      // The build the reload landed on took the kept change up again: the second chosen change,
      // which the route now lets through, as it does every later one.
      change.land();
      await expect
        .poll(async () => (await getIssue(parent)).status, {
          message:
            "the drop's chosen change, out as the page reloaded into an older build, did not land",
          timeout: 15_000,
        })
        .toBe("backlog");
      expect(
        madeChanges(posts).length,
        "the change that landed was not the one the reload took up again"
      ).toBe(2);
    }
  );
});

// The mark of a drop's given-up place is made only as the question closes while its chosen change
// is out (`markGivenUp`, board-moves.ts; `boardPlaceWrite`, board-place.ts). A copy of the tab
// gets the tab's `sessionStorage`, so a copy made while the question is still open takes the kept
// chosen change up again with no press of its own (`Writes.resume`) and holds no mark: it says
// nothing of the place, which the original tab, whose question stays open, writes. Here a lone
// card is seeded in Backlog before a tree whose parent is in Todo; the reader drops the parent
// onto the top of the lone card, chooses Move them with it, and leaves the question open while the
// change is held at the route; the tab is copied into a second page (`copyTab`) that holds the
// chosen change at the route too and opens the same board, whose resumed change is held there;
// the original's change lands, its question closes by itself and the board places the card at the
// head of Backlog; then the copy's change lands, and Dispatch answers its key with the answer it
// kept. The copy's Pending changes assertion fails where a drop's chosen change that lands with
// no press of its page waiting for it says the place was not kept.
// SLOW(>=2s): a seeded lone card and tree of four issues, two loads of the board, a whole-card
// drag, the question's dry runs, two held changes' landings and the place PATCH.
test("parent-status-choice: a copy of the tab made while the question is open says nothing of the place once the original tab writes it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const seed = await seedLoneCardBeforeTree("Copied tab");
  const { lone, tree } = seed;
  const parent = tree.parent.key;
  const changePath = `/api/v1/issues/${parent}/status-change`;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    const backlog = page.getByRole("region", { name: "Backlog", exact: true });
    await expect(backlog.getByRole("article")).toHaveCount(2);
    // A drop in the top of a card goes above it: over the lone card, at the head of Backlog.
    await mouseDrag(
      page,
      page.locator(`[data-board-card="${parent}"]`),
      backlog.getByRole("article", { name: `${lone.key} ${lone.title}` }),
      4
    );
    const shelving = question(page, parent, "backlog");
    await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();

    // The copy takes the change the original keeps up again with no press, and its shell says it
    // is saving while the copy's own route holds it.
    const copy = await copyTab(page);
    await copy.setViewportSize({ width: 1920, height: 900 });
    const copyChange = await holdChosenChange(copy, parent);
    const copyPosts = watchWrites(copy, "POST", changePath, isStatusChange);
    await openBoard(copy, false);
    await expect.poll(() => madeChanges(copyPosts).length).toBe(1);
    const copySaving = pendingWrites(copy).getByRole("status");
    await expect(copySaving).toBeVisible();

    // The original's change lands with its question open, which closes by itself, and the board
    // places the card at the drop. The place PATCH follows the landing, so the ranks are read
    // again until it has landed.
    change.land();
    await expect(shelving).toHaveCount(0);
    await expect
      .poll(() => parentRanksFirst(seed), {
        message:
          "the parent was not placed before the lone card and its moved children at the head of Backlog",
        timeout: 15_000,
      })
      .toBe(true);
    const placed = (await getIssue(parent)).rank;

    // Then the copy's change lands, and the copy's store lets go of it: its shell says no more
    // that it is saving.
    const copyAnswered = answerTo(copy, "POST", changePath);
    copyChange.land();
    expect((await copyAnswered).ok(), "Dispatch refused the copy's resumed change").toBe(true);
    await expect(copySaving).toHaveCount(0);
    await expect(
      pendingWrites(copy)
        .getByRole("listitem")
        .filter({ hasText: new RegExp(`\\b${parent}\\b`) }),
      "a not-kept line was said in a copy of the tab for a place the original wrote"
    ).toHaveCount(0);
    expect(
      (await getIssue(parent)).rank,
      "the parent no longer ranks where the original tab placed it"
    ).toBe(placed);
  } finally {
    await context.close();
  }
});

// A drop whose question closed while its chosen change was out gives its place up, and a change
// refused once the board has gone is kept in the shell's Pending changes with Retry and Discard,
// where a later Retry can land it. The place's mark (`boardPlaceWrite`, board-place.ts) cannot
// wait for that Retry, which joins the card's line behind it, so at its turn it says that the
// place was not kept, in words that do not say the change landed (`placeNotKeptMessage`'s
// "not landed"), with Discard and no Retry: nothing else says it once the Retry lands. Here the
// reader drops a parent's card into Backlog on the flat board, chooses Move them with it and
// presses Escape while the change is held at the route; leaves the board for the Inbox; the route
// refuses the held change with a 403, which is no conflict, so Pending changes offers its Retry;
// the hold comes off the route, the reader presses Retry on the change's line, and the change
// goes through to Dispatch and lands. The first not-kept line assertion fails where the mark says
// nothing for a change that did not land once its refusal is kept, or where only a landing says
// it; the assertions after the Retry fail where its landing takes that line away, changes its
// words or says it a second time, and where a place PATCH of the card goes out once it lands.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs, a page change, the held change's refusal and its Retry's landing.
test("parent-status-choice: a drop whose question closed while its chosen change was out is said in the shell's Pending changes as not kept once the change is refused after the board has gone, and stays said once a Retry lands", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Not kept refused");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    const patches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
    await openBoard(page, false);
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page
        .getByRole("region", { name: "In progress", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await leaveBoardForInbox(page);

    // The route refuses the held change with no conflict, so the shell's Pending changes keeps it
    // with its Retry.
    const label = `${parent} set to ${statusText("backlog")}`;
    const refusal = "The status change was refused.";
    change.refuse(refusal);
    const changeLine = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
    await expect(
      changeLine,
      "the shell's Pending changes says nothing of the change refused once the board had gone"
    ).toContainText(`Not saved: ${label} — ${refusal}`);
    const retry = changeLine.getByRole("button", { exact: true, name: "Retry" });
    await expect(retry).toBeVisible();

    // The mark says beside it, in words that do not say the change landed, that the place was
    // not kept, with Discard and no Retry.
    const said = `Not saved: ${parent} moved on the board — ${placeNotKeptMessage(parent, "not landed")}`;
    const notKept = pendingWrites(page)
      .getByRole("listitem")
      .filter({ hasText: `${parent} moved on the board` });
    await expect(
      notKept,
      "the shell's Pending changes says nothing of the given-up place once its change was refused after the board had gone"
    ).toContainText(said);
    await expect(notKept.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    await expect(
      notKept.getByRole("button", { exact: true, name: "Retry" }),
      "the given-up place offered a Retry that cannot succeed"
    ).toHaveCount(0);

    // The hold comes off the route, and the reader presses Retry on the change's line: the change
    // goes through to Dispatch and lands.
    await change.release();
    await retry.click();
    await expect
      .poll(async () => (await getIssue(parent)).status, {
        message: "the Retry of the refused change did not land in Dispatch",
        timeout: 15_000,
      })
      .toBe("backlog");
    await expect(changeLine, "the change's line stayed once its Retry landed").toHaveCount(0);
    await expect(
      notKept,
      "the given-up place was said other than once after the change's Retry landed"
    ).toHaveCount(1);
    await expect(
      notKept,
      "the given-up place's words changed once the change's Retry landed"
    ).toContainText(said);
    expect(
      placeBodies(patches),
      "a place PATCH of the card went out once the change's Retry landed"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

// The mark of a drop's given-up place (`boardPlaceWrite`, board-place.ts) is made as the question
// closes while the chosen change is out, and waits behind that change on the card's line, sending
// nothing: the shell's Pending changes shows it only once it is refused (`once-refused`,
// write-storage.ts), so while the change is out it counts the change alone and names no move of
// the card, which would say that a place of the drop is about to be written. Here the reader drops
// a parent's card into Backlog on the flat board, chooses Move them with it and presses Escape
// while the change is held at the route; once the question is gone, Pending changes counts the
// change as a write within its deadline (`Saving 1 change…`), and names no line; then the change
// lands, and the board says the place was not kept. The `moved on the board` assertion follows
// the question's going, which the page draws in the task that makes the mark, so by then the mark
// is drawn wherever it is shown: it fails where Pending changes shows the mark while it waits
// behind its change, as a board move waiting to send.
// SLOW(>=2s): a seeded tree of four issues, a load of the board, a whole-card drag, the
// question's dry runs and the held change's landing.
test("parent-status-choice: while a drop's chosen change is out after its question closed, the shell's Pending changes names no move of the card on the board", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Mark unsaid");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await openBoard(page, false);
    // This returns once the question is gone, which the page draws in the task that closed it and
    // made the mark.
    await dropIntoBacklogLeftOut(
      page,
      parent,
      page
        .getByRole("region", { name: "In progress", exact: true })
        .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    const pending = pendingWrites(page);
    await expect(
      pending.getByRole("status"),
      "the shell's Pending changes did not count the chosen change out"
    ).toHaveText("Saving 1 change…");
    await expect(
      pending.getByRole("listitem").filter({ hasText: `${parent} moved on the board` }),
      "the shell's Pending changes named the mark waiting behind its change as a move of the card"
    ).toHaveCount(0);

    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("backlog");
    await expect(
      page.getByRole("region", { name: "Project board" }).getByRole("alert"),
      "the board did not say that the drop's place was not kept"
    ).toHaveText(placeNotKeptMessage(parent, "landed"));
  } finally {
    await context.close();
  }
});

// A reload more than five minutes after a write's press takes the write up refused as
// interrupted, for the reader to Retry under its key or discard (`KEPT_SEND_RESUME_MS`,
// write-storage.ts): something they did that long ago may no longer be what they mean. The mark
// of a drop's given-up place (`boardPlaceWrite`, board-place.ts) sends nothing, so that age is no
// rule of its own (`WriteKind.resumesAtAnyAge`): it is taken up on its own, waits behind the
// change, and at its turn finds the change kept refused with a Retry, so it says that the place
// was not kept in words that do not say the change landed, with Discard and no Retry. Here the
// reader drops a parent's card into Backlog on the flat board, chooses Move them with it and
// presses Escape while the change is held at the route; the page reloads with the press of every
// write it keeps moved six minutes earlier as the load begins (`reloadAsIfPressedEarlier`), the
// one fact the age rule reads, with the page's clock and timers left as they are; Pending changes
// then holds the change refused as interrupted, with Retry, and the mark's line beside it. The
// mark's words assertion fails where the store's age rule applies to the mark, which then comes
// back refused as interrupted, in words about a request it never sent. Its Retry assertion
// follows that line, which is drawn only once the mark has been refused at its turn.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs and a reload with the chosen change held at the route.
test("parent-status-choice: a drop's chosen change taken up more than five minutes after its question closed, and refused as interrupted, is said as not kept with no Retry on the mark", async ({
  browser,
}) => {
  await landTakenUpAfterReload(
    browser,
    "Not kept aged",
    "closed",
    // Six minutes, past the five a reload makes a write again on its own within.
    (page) => reloadAsIfPressedEarlier(page, KEPT_SEND_RESUME_MS + 60_000),
    async ({ page, parent }) => {
      const label = `${parent} set to ${statusText("backlog")}`;
      const changeLine = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
      await expect(
        changeLine,
        "the chosen change was not taken up refused as interrupted"
      ).toContainText(`Not saved: ${label} — this page was closed before Dispatch confirmed it.`);
      await expect(changeLine.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();

      const notKept = pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: `${parent} moved on the board` });
      await expect(
        notKept,
        "the mark taken up more than five minutes after its question closed did not say the place was not kept"
      ).toContainText(
        `Not saved: ${parent} moved on the board — ${placeNotKeptMessage(parent, "not landed")}`
      );
      await expect(notKept.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
      await expect(
        notKept.getByRole("button", { exact: true, name: "Retry" }),
        "the mark offered a Retry that cannot place the card"
      ).toHaveCount(0);
    }
  );
});

// A drop's chosen change waits behind an earlier write of its card on the card's line when the
// page reloads: the store takes the three writes up again in press order, and the change, never
// sent, is the reader's to discard in Pending changes. A change discarded unsent never landed, so
// the mark of the drop's given-up place (`boardPlaceWrite`, board-place.ts), whose turn comes
// once the earlier write has landed, says nothing: since its take-up it listens for what becomes
// of the change (`Writes.onOutcome`), and it heard the change was discarded. The earlier write is
// a priority set on the card, and not a move of the card: every board move and the drop's own turn
// share the board's scope (board-moves.ts), so the drop would wait for a held move rather than
// queue its change behind it. Here the reader sets the parent's priority on its card on the flat
// board, a save the route holds (`holdIssuePatches`); drops the parent's card into Backlog and
// chooses Move them with it, whose change queues behind that save, and presses Escape; reloads,
// and discards the change, still waiting to send; sets the priority again, a later save that
// joins the card's line behind the mark; and lets the route pass the saves, which land in turn.
// The not-kept assertion follows the later save's landing, which the store sends only once the
// mark's turn has come and gone, so a line the mark said is drawn by then: it fails where the
// mark's take-up reads a change the store no longer holds as one that landed.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, and three saves the route holds for at least three seconds each.
test("parent-status-choice: a drop's chosen change discarded unsent after a reload says nothing of the card's place", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Discarded unsent");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const saves = await holdIssuePatches(page, parent);
    const posts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${parent}/status-change`,
      isStatusChange
    );
    await openBoard(page, false);
    const card = page
      .getByRole("region", { name: "In progress", exact: true })
      .getByRole("article", { name: `${parent} ${tree.parent.title}` });
    const priority = page.getByRole("combobox", { name: `Priority of ${parent}` });

    // The parent's priority, set on its card: a save of the card's line the route holds.
    await priority.selectOption("1");
    await expect.poll(() => saves.sent.length).toBe(1);
    // The drop's chosen change queues behind that save on the card's line.
    await dropIntoBacklogLeftOut(
      page,
      parent,
      card,
      page.getByRole("region", { name: "Backlog", exact: true })
    );

    // The page the reload brings up takes the three writes up in press order: the save, sent
    // again under its key and held at the route again; the change, waiting behind it unsent; and
    // the mark behind the change.
    await page.reload();
    await expect(card).toBeVisible();
    await expect.poll(() => saves.sent.length).toBe(2);
    const label = `${parent} set to ${statusText("backlog")}`;
    const changeLine = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
    await expect(
      changeLine,
      "the chosen change taken up after the reload was not waiting to send"
    ).toContainText(`${label} — Waiting to send`);
    await changeLine.getByRole("button", { exact: true, name: "Discard" }).click();
    await expect(changeLine).toHaveCount(0);

    // A later save of the parent's priority joins the card's line behind the mark, and goes only
    // once the mark's turn has come; then the route passes the saves, which land in turn.
    await priority.selectOption("2");
    saves.release();
    await expect
      .poll(async () => (await getIssue(parent)).priority, {
        message:
          "the priority set after the reload, behind the mark on the card's line, did not land",
        timeout: 15_000,
      })
      .toBe(2);
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: `${parent} moved on the board` }),
      "the mark said the place of a change the reader discarded unsent was not kept"
    ).toHaveCount(0);
    expect(madeChanges(posts), "the chosen change the reader discarded unsent went out").toEqual(
      []
    );
  } finally {
    await context.close();
  }
});

/** Every `KeptState` status of a kept write still waiting its turn or going out, not yet refused
 *  (`KeptState`, write-storage.ts): matches `isLive` in `write-store.ts`. */
const LIVE_KEPT_STATES: Readonly<Record<Exclude<KeptState["status"], "refused">, true>> = {
  late: true,
  queued: true,
  sending: true,
};

/** How many kept writes of `boardPlaceWrite` in `page`'s `sessionStorage` (`dispatch.write:<key>`,
 *  write-storage.ts) are still waiting or going out (`queued`, `sending` or `late`): once the
 *  mark's turn has come and gone it is either gone (ended with nothing said) or `refused` (said
 *  the place was not kept), so this reaches 0 either way. */
function liveBoardPlaceMarks(page: Page): Promise<number> {
  return page.evaluate(
    ({ kind, liveStates }) => {
      let count = 0;
      for (const [name, json] of Object.entries(window.sessionStorage)) {
        if (!name.startsWith("dispatch.write:")) continue;
        let kept: unknown;
        try {
          kept = JSON.parse(json);
        } catch {
          continue;
        }
        if (typeof kept !== "object" || kept === null) continue;
        const entry = kept as Partial<KeptWrite>;
        if (
          entry.kind === kind &&
          typeof entry.state === "object" &&
          entry.state !== null &&
          liveStates.includes(entry.state.status)
        ) {
          count += 1;
        }
      }
      return count;
    },
    { kind: boardPlaceWrite.name, liveStates: Object.keys(LIVE_KEPT_STATES) }
  );
}

/** What `refuseAndRetryWhileSignOutHolds` leaves the page at once the reader has retried the
 *  refused change while the second tab's sign-out still holds this tab's writes: the page, the
 *  parent, the retried change's line in Pending changes, the signing-out tab, and the status
 *  changes (`posts`) of the parent the page sent. */
interface RetriedWhileSignOutHolds {
  readonly changeLine: Locator;
  readonly page: Page;
  readonly parent: string;
  readonly posts: readonly KeyedWrite<StatusChangeInput>[];
  readonly signOut: SilentSignOutTab;
}

/**
 * The steps the three sign-out rows below share: reloads after a closed drop
 * (`landTakenUpAfterReload`), holds this tab's writes behind a second tab's silent sign-out
 * (`openSilentSignOutTab`), refuses the taken-up change with a 403 while that hold delays the
 * mark's turn, retries it so it rejoins the card's line behind the mark while the hold still
 * stands, and hands that state (`RetriedWhileSignOutHolds`) to `afterRetry`.
 */
async function refuseAndRetryWhileSignOutHolds(
  browser: Browser,
  name: string,
  afterRetry: (held: RetriedWhileSignOutHolds) => Promise<void>
): Promise<void> {
  await landTakenUpAfterReload(
    browser,
    name,
    "closed",
    (page) => page.reload(),
    async ({ change, page, parent, posts }) => {
      await expect.poll(() => madeChanges(posts).length).toBe(2);

      const signOut = await openSilentSignOutTab(page.context());
      try {
        await signOut.start();
        const label = `${parent} set to ${statusText("backlog")}`;
        const changeLine = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
        await expect(
          changeLine,
          "the first tab did not hold its chosen change for the other tab's sign-out"
        ).toContainText(`${label} — Waiting for a sign-out in another tab`);

        // Refuse the held change with no conflict while the other tab's sign-out holds this tab's
        // writes, so the mark's turn is delayed and Pending changes offers Retry on the change.
        const refusal = "The status change was refused.";
        change.refuse(refusal);
        await expect(
          changeLine,
          "the shell's Pending changes did not show the change refused after the reload"
        ).toContainText(`Not saved: ${label} — ${refusal}`);
        const retry = changeLine.getByRole("button", { exact: true, name: "Retry" });
        await expect(retry).toBeVisible();
        await change.release();
        await page.bringToFront();
        await retry.click();
        await expect(
          changeLine,
          "the retried change was not held behind the other tab's sign-out"
        ).toContainText(`${label} — Waiting for a sign-out in another tab`);

        await afterRetry({ changeLine, page, parent, posts, signOut });
      } finally {
        await signOut.cleanup();
      }
    }
  );
}

/** What the two sign-out rows that let the Retry land share after `refuseAndRetryWhileSignOutHolds`:
 *  closes the signing-out tab without its sign-out reaching Dispatch, waits for the hold to lift
 *  and the retried change behind the mark to land, and waits for its line to leave Pending changes
 *  so assertions after this follow the mark's turn. */
async function closeSignOutAndLand({
  changeLine,
  parent,
  signOut,
}: Pick<RetriedWhileSignOutHolds, "changeLine" | "parent" | "signOut">): Promise<void> {
  // Close the signing-out tab without its sign-out reaching Dispatch, so alice stays signed in,
  // the hold lifts, the mark takes its turn, and the retried change behind it lands.
  await signOut.close();
  await expect
    .poll(async () => (await getIssue(parent)).status, {
      message: "the retried change behind the mark did not land once the sign-out hold lifted",
      timeout: 15_000,
    })
    .toBe("backlog");
  // The retried change's line leaves once the page has its landing, and the store sent it only
  // after the mark's turn: assertions after this follow that turn.
  await expect(
    changeLine,
    "the retried change's line stayed in Pending changes after it landed"
  ).toHaveCount(0);
}

// After a reload, the mark of a drop's given-up place (`boardPlaceWrite`, board-place.ts) waits
// behind the drop's chosen change on the card's line, listens for what becomes of it
// (`Writes.onOutcome`), and says the landed words only for a landing it heard of. Another tab's
// sign-out of the same person holds this tab's writes (`Writes.holdFor`), delaying the mark's turn
// after Dispatch refuses the change; if the reader retries the change while that hold stands, the
// Retry rejoins the card's line behind the mark, so at the mark's turn the store holds it again
// waiting behind the mark rather than refused, and the mark, having heard a refusal rather than a
// landing, says the not-landed words (`placeNotKeptMessage`'s "not landed") and never the landed
// words. Here `refuseAndRetryWhileSignOutHolds` drops a parent's card into Backlog on the flat
// board, chooses Move them with it and presses Escape while the change is held at the route, which
// makes the mark; reloads, so the store takes up the change, held at the route again, with the
// mark behind it; opens a second tab of the same context whose `POST /auth/logout` goes to a
// silent local server and presses Sign out there, holding this tab's writes; refuses the held
// change with a 403, takes the hold off the route and presses Retry on the change's line; then
// `closeSignOutAndLand` closes the signing-out tab without its sign-out reaching Dispatch, so alice
// stays signed in, the hold lifts, the mark takes its turn and the retried change lands. The
// landed-words assertion follows that landing, which the store sends only once the mark's turn has
// come and gone: it fails where a resumed mark reads a refused, then retried, change that the store
// no longer holds refused as one that landed (`placeNotKeptMessage`'s "landed").
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a second tab's sign-out and the `SIGN_OUT_SETTLE_MS` wait for the gone
// tab's hold to lift.
test("parent-status-choice: a drop's chosen change refused after a reload and retried while another tab's sign-out holds this tab's writes says no landed words for the card's place", async ({
  browser,
}) => {
  await refuseAndRetryWhileSignOutHolds(browser, "Refused and retried", async (held) => {
    await closeSignOutAndLand(held);
    await expect(
      pendingWrites(held.page)
        .getByRole("listitem")
        .filter({ hasText: placeNotKeptMessage(held.parent, "landed") }),
      "the mark said the drop's change landed after the question closed although it was refused and retried"
    ).toHaveCount(0);
  });
});

// After a reload, the mark of a drop's given-up place (`boardPlaceWrite`, board-place.ts) says the
// landed words only for a landing it heard of: a change it has no word of, and that the store does
// not hold, may never have reached Dispatch, so it says that the place was not kept in words that
// do not say the change landed, which stay true whatever became of it. Here the reader sets the
// parent's priority on its card on the flat board, a save the route holds (`holdIssuePatches`);
// drops the parent's card into Backlog and chooses Move them with it, whose change queues behind
// that save, and presses Escape; in the same page, before any reload, discards the change, still
// waiting to send, on its line in Pending changes; reloads, so the store takes up the save, sent
// again under its key and held at the route again, and the mark behind it, and no change, which
// the tab no longer keeps; and lets the route pass the saves, which land. The not-landed
// assertion waits for the mark's line, which Pending changes draws only once the mark has been
// refused at its turn: it fails where a resumed mark reads a change it has no word of, and that
// the store does not hold, as one that landed, and says the landed words (`placeNotKeptMessage`'s
// "landed"). The landed-words assertion follows that line.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, and two saves the route holds for at least three seconds each.
test("parent-status-choice: a drop's chosen change discarded unsent behind an earlier write before a reload is said as not kept in words that do not say it landed", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Discarded before reload");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const saves = await holdIssuePatches(page, parent);
    await openBoard(page, false);
    const card = page
      .getByRole("region", { name: "In progress", exact: true })
      .getByRole("article", { name: `${parent} ${tree.parent.title}` });

    // The parent's priority, set on its card: a save of the card's line the route holds.
    await page.getByRole("combobox", { name: `Priority of ${parent}` }).selectOption("1");
    await expect.poll(() => saves.sent.length).toBe(1);
    // The drop's chosen change queues behind that save on the card's line.
    await dropIntoBacklogLeftOut(
      page,
      parent,
      card,
      page.getByRole("region", { name: "Backlog", exact: true })
    );

    // In the same page, before any reload, the reader discards the change, never sent.
    const label = `${parent} set to ${statusText("backlog")}`;
    const changeLine = pendingWrites(page).getByRole("listitem").filter({ hasText: label });
    await expect(
      changeLine,
      "the chosen change was not waiting to send behind the held save"
    ).toContainText(`${label} — Waiting to send`);
    await changeLine.getByRole("button", { exact: true, name: "Discard" }).click();
    await expect(changeLine).toHaveCount(0);

    // The page the reload brings up takes up the save, sent again under its key and held at the
    // route again, and the mark behind it; then the route passes the saves, which land.
    await page.reload();
    await expect(card).toBeVisible();
    await expect.poll(() => saves.sent.length).toBe(2);
    saves.release();
    await expect
      .poll(async () => (await getIssue(parent)).priority, {
        message: "the priority save taken up after the reload, ahead of the mark, did not land",
        timeout: 15_000,
      })
      .toBe(1);

    // The mark's line, which Pending changes draws only once the mark has been refused at its
    // turn, after the save's landing reached the page.
    const notKept = pendingWrites(page)
      .getByRole("listitem")
      .filter({ hasText: `${parent} moved on the board` });
    await expect(
      notKept,
      "the mark of a change discarded unsent before the reload did not say the place was not kept in words that do not say it landed"
    ).toContainText(
      `Not saved: ${parent} moved on the board — ${placeNotKeptMessage(parent, "not landed")}`
    );
    // This follows the mark's line above, so the mark's turn has come and gone by then.
    await expect(
      pendingWrites(page)
        .getByRole("listitem")
        .filter({ hasText: placeNotKeptMessage(parent, "landed") }),
      "the mark said a change the reader discarded unsent before the reload had landed"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// After a reload, the mark of a drop's given-up place (`boardPlaceWrite`, board-place.ts) says the
// place was not kept wherever what its change comes to is still open, and a refused change the
// reader retries before the mark's turn is still open: the Retry rejoins the card's line behind
// the mark, which cannot wait for it, and nothing else says the place was not kept once the Retry
// lands. Here the reader drops a parent's card into Backlog on the flat board, chooses Move them
// with it and presses Escape while the change is held at the route, which makes the mark; reloads,
// so the store takes up the change, held at the route again, with the mark behind it; opens a
// second tab of the same context whose `POST /auth/logout` goes to a silent local server and
// presses Sign out there, holding this tab's writes; refuses the held change with a 403, takes the
// hold off the route and presses Retry on the change's line; then closes the signing-out tab
// without its sign-out reaching Dispatch, so alice stays signed in, the hold lifts, the mark takes
// its turn and the retried change lands. The not-kept assertions follow the retried change's line
// leaving Pending changes, which the page draws only once that change has landed, and the store
// sends it only once the mark's turn has come and gone: the words assertion fails where a resumed
// mark reads a refused change that a Retry has made again as one that ended, and says nothing;
// the count assertion fails where the place is said more than once.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a second tab's sign-out and the `SIGN_OUT_SETTLE_MS` wait for the gone
// tab's hold to lift.
test("parent-status-choice: a drop's chosen change refused after a reload and retried while another tab's sign-out holds this tab's writes is said as not kept once the retry lands", async ({
  browser,
}) => {
  await refuseAndRetryWhileSignOutHolds(browser, "Retried not kept", async (held) => {
    await closeSignOutAndLand(held);
    const notKept = pendingWrites(held.page)
      .getByRole("listitem")
      .filter({ hasText: `${held.parent} moved on the board` });
    await expect(
      notKept,
      "the mark said nothing of the place though its refused change was retried and landed"
    ).toContainText(
      `Not saved: ${held.parent} moved on the board — ${placeNotKeptMessage(held.parent, "not landed")}`
    );
    await expect(
      notKept,
      "the given-up place was said other than once after the retried change landed"
    ).toHaveCount(1);
  });
});

// After a reload, the mark of a drop's given-up place (`boardPlaceWrite`, board-place.ts) listens
// for what becomes of its change (`Writes.onOutcome`) and matches the change by store id or
// pressed key (`matchChange`). A Retry after a Dispatch refusal makes the change again under a new
// key while keeping its store id (`Writes.retry`), and joins the card's line behind the mark
// unsent, so while another tab's sign-out holds this tab's writes Pending changes still offers
// Discard on the retried change (`PendingWritesIndicator.tsx`'s `heldForSignOut` branch). If the
// reader discards it before the hold lifts, the mark hears the discard and at its turn says
// nothing (`sayPlace`). Here `refuseAndRetryWhileSignOutHolds` drops a parent's card into Backlog
// on the flat board, chooses Move them with it and presses Escape while the change is held at the
// route, which makes the mark; reloads, so the store takes up the change, held at the route again,
// with the mark behind it; opens a second tab of the same context whose `POST /auth/logout` goes
// to a silent local server and presses Sign out there, holding this tab's writes; refuses the held
// change with a 403, takes the hold off the route and presses Retry on the change's line; then,
// while the hold still stands, the reader presses Discard on the retried change's line and sees it
// go, and closes the signing-out tab without its sign-out reaching Dispatch, so alice stays signed
// in, the hold lifts and the mark takes its turn. A `once-refused` mark shows nothing while it
// waits, so the assertions follow the store's kept writes (`liveBoardPlaceMarks`) holding no
// `board-place` entry still waiting or going out (`queued`, `sending` or `late`): once the mark's
// turn has come and gone, its entry is either removed (ended with nothing said) or `refused`
// (with Pending changes already drawn in the same task's sync flush). The Pending changes no-line
// assertion fails where `boardPlaceWrite.resume` matches outcomes by pressed key alone, misses the
// discard of the Retry's new key, and at its turn says the place was not kept in the not-landed
// words; the status and `madeChanges(posts)` assertions fail where the discarded Retry still went
// out once the hold lifted.
// SLOW(>=2s): a seeded tree of four issues, two loads of the board, a whole-card drag, the
// question's dry runs, a second tab's sign-out and the `SIGN_OUT_SETTLE_MS` wait for the gone
// tab's hold to lift.
test("parent-status-choice: a drop's chosen change refused after a reload, retried and then discarded while another tab's sign-out holds this tab's writes says nothing of the card's place", async ({
  browser,
}) => {
  await refuseAndRetryWhileSignOutHolds(
    browser,
    "Retried then discarded",
    async ({ changeLine, page, parent, posts, signOut }) => {
      await changeLine.getByRole("button", { exact: true, name: "Discard" }).click();
      await expect(changeLine, "the discarded change's line stayed in Pending changes").toHaveCount(
        0
      );
      expect(
        await liveBoardPlaceMarks(page),
        "the board-place mark was not waiting behind the sign-out hold before it lifted"
      ).toBe(1);

      // Close the signing-out tab without its sign-out reaching Dispatch, so alice stays signed
      // in, the hold lifts and the mark takes its turn.
      await signOut.close();
      await expect
        .poll(() => liveBoardPlaceMarks(page), {
          message: "the board-place mark did not finish its turn once the sign-out hold lifted",
          timeout: 15_000,
        })
        .toBe(0);

      await expect(
        pendingWrites(page)
          .getByRole("listitem")
          .filter({ hasText: `${parent} moved on the board` }),
        "the mark said the place was not kept though the reader discarded the retried change"
      ).toHaveCount(0);
      expect(
        (await getIssue(parent)).status,
        "the parent's status changed although the reader discarded the retried change"
      ).toBe("in_progress");
      expect(madeChanges(posts), "the retried change the reader discarded went out").toHaveLength(
        2
      );
    }
  );
});
