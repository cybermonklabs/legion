import type { Issue, StatusChangeEntry, StatusChangeInput } from "../web/src/api/types";
import { WAY_OUT_LABELS } from "../web/src/features/issue/parent-status/ParentStatusDialog";
import type { ParentStatusOption } from "../web/src/features/issue/parent-status/useParentStatusMove";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { statusText } from "../web/src/features/project/board-model";
import { placeNotKeptMessage } from "../web/src/features/project/board-place";
import { STOPPED_WRITE_WORDS } from "../web/src/features/writes/write-words";
import {
  changeIssueStatus,
  createIssue,
  createProject,
  getIssue,
  listIssues,
  patchIssue,
} from "./api";
import { mouseDrag } from "./board-drag";
import { listTrigger, pickFromList } from "./filters";
import { gotoIssue } from "./issue-page";
import { type KeyedWrite, keptWrites, pendingWrites, watchWrites } from "./keyed-writes";
import { isLiveSocketUrl } from "./live-socket-watch";
import { goOffline, stopOfflineWrite } from "./offline-writes";
import { holdIssuePatches, listRead, logReads, readAnsweredSince, stopTrying } from "./pick-writes";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

/** What each choice's button says (`CHOICE_LABELS`, ParentStatusDialog.tsx), as a person reads
 *  it and clicks it. */
const choiceLabel: Readonly<Record<ParentStatusOption, string>> = {
  include_children: "Move them with it",
  include_parent: "Move the parents into work too",
  unlink_children: "Unlink them",
};

/** An issue as Dispatch holds it: its status and its parent. */
interface Standing {
  readonly parent: string | null;
  readonly status: string;
}

/** The issues `seedTree` seeds: a parent in work with open issues two levels under it - a child
 *  in `todo` over a grandchild in `in_progress`, and a child in `backlog` - and how each was
 *  seeded. */
interface SeededTree {
  readonly grandchild: Issue;
  readonly parent: Issue;
  readonly seeded: Record<string, Standing>;
  readonly waiting: Issue;
  readonly working: Issue;
}

/** A parent with open issues two levels under it (`SeededTree`), named for `name`. The parent is
 *  left in work, or in `parentStatus` where the caller names another: the board's rows seed it
 *  in Todo, one status away from the Backlog they move it to. */
async function seedTree(name: string, parentStatus = "in_progress"): Promise<SeededTree> {
  const parent = await createIssue({ project: "CORE", title: `${name} parent` });
  const working = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: `${name} child in todo`,
  });
  const grandchild = await createIssue({
    parent: working.key,
    project: "CORE",
    title: `${name} grandchild`,
  });
  const waiting = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: `${name} child in backlog`,
  });
  await Promise.all([
    patchIssue(parent.key, { status: parentStatus }),
    patchIssue(working.key, { status: "todo" }),
    patchIssue(grandchild.key, { status: "in_progress" }),
    patchIssue(waiting.key, { status: "backlog" }),
  ]);
  const seeded: Record<string, Standing> = {
    [parent.key]: { parent: null, status: parentStatus },
    [working.key]: { parent: parent.key, status: "todo" },
    [grandchild.key]: { parent: working.key, status: "in_progress" },
    [waiting.key]: { parent: parent.key, status: "backlog" },
  };
  return { grandchild, parent, seeded, waiting, working };
}

/** Each issue of CORE, or each of `keys`, as Dispatch holds it now. */
async function standing(keys?: readonly string[]): Promise<Record<string, Standing>> {
  const issues = await listIssues("CORE");
  return Object.fromEntries(
    issues
      .filter((issue) => keys === undefined || keys.includes(issue.key))
      .map((issue) => [issue.key, { parent: issue.parent, status: issue.status }])
  );
}

/** Whether a body the page sent to the status-change route is one. */
function isStatusChange(body: unknown): body is StatusChangeInput {
  return typeof body === "object" && body !== null && "status" in body;
}

/** The status changes of `posts` that are no dry run: what the page wrote, not what it checked. */
function madeChanges(posts: readonly KeyedWrite<StatusChangeInput>[]): StatusChangeInput[] {
  return posts.map(({ input }) => input).filter((input) => input.dry_run !== true);
}

/** The question a status write of `key` to `status` asks while Dispatch's rule would refuse it
 *  (`ParentStatusDialog`). */
function question(page: Page, key: string, status: string): Locator {
  return page.getByRole("dialog", { name: `Move ${key} to ${statusText(status)}?` });
}

/** One issue as a choice's list says the change leaves it (`entryText`, ParentStatusDialog.tsx). */
function entryLine(entry: Pick<StatusChangeEntry, "key" | "parent" | "status">): string {
  const parent = entry.parent === null ? "no parent" : `under ${entry.parent}`;
  return `${entry.key}: ${statusText(entry.status)}, ${parent}`;
}

/** `lines` in one order, so two lists are compared for what they hold. */
function sorted(lines: readonly string[]): string[] {
  return [...lines].sort();
}

/**
 * Holds `dialog`, the question of `key`'s move to `status`, to what Dispatch says of that move
 * now: it names `holders` as the issues that stop the move, each with its relation to `key` and
 * its status; it offers `options` and no other choice; and under each choice it lists what the
 * test's own call of the API's dry run of that option answers. Answers those dry runs' entries.
 */
async function expectQuestion(
  dialog: Locator,
  key: string,
  status: string,
  holders: readonly { readonly key: string; readonly relation: "child" | "parent" }[],
  options: readonly ParentStatusOption[]
): Promise<Partial<Record<ParentStatusOption, readonly StatusChangeEntry[]>>> {
  const named = await Promise.all(
    holders.map(async ({ key: holder, relation }) => {
      const issue = await getIssue(holder);
      return `${issue.key} ${issue.title} (${relation}, ${statusText(issue.status)})`;
    })
  );
  await expect(
    dialog.getByRole("list", { name: "Issues that stop this change" }).getByRole("listitem")
  ).toHaveText(named);
  await expect(dialog.getByRole("list", { name: "Choices" }).getByRole("button")).toHaveText(
    options.map((option) => choiceLabel[option])
  );
  const answers: Partial<Record<ParentStatusOption, readonly StatusChangeEntry[]>> = {};
  for (const option of options) {
    const input: StatusChangeInput = { dry_run: true, status };
    input[option] = true;
    const changed = (await changeIssueStatus(key, input)).changed ?? [];
    await expect(
      dialog
        .getByRole("list", { name: `What ${choiceLabel[option]} changes` })
        .getByRole("listitem")
    ).toHaveText(changed.map(entryLine));
    answers[option] = changed;
  }
  return answers;
}

/** The chosen change `holdChosenChange` holds at the route: let through to Dispatch (`land`), or
 *  answered with a refusal (`refuse`), and the hold taken off the route once that change has gone
 *  through it (`release`), so no handler of a past change is left on the page. */
interface HeldChange {
  readonly land: () => void;
  readonly refuse: (message: string) => void;
  readonly release: () => Promise<void>;
}

/** Holds each status change of `key` the page makes that is no dry run - a chosen change - at the
 *  route, until the row lets it through to Dispatch (`land`) or answers it with a refusal whose
 *  message is `message` (`refuse`). */
async function holdChosenChange(page: Page, key: string): Promise<HeldChange> {
  const answer = Promise.withResolvers<string | undefined>();
  const gone = Promise.withResolvers<void>();
  const url = `**/api/v1/issues/${key}/status-change`;
  await page.route(url, async (route) => {
    const request = route.request();
    if (request.method() !== "POST" || (request.postDataJSON() as StatusChangeInput).dry_run) {
      return route.fallback();
    }
    const refusal = await answer.promise;
    await (refusal === undefined
      ? route.fallback()
      : route.fulfill({ json: { error: refusal }, status: 403 }));
    gone.resolve();
  });
  return {
    land: () => answer.resolve(undefined),
    refuse: (message) => answer.resolve(message),
    release: async () => {
      await gone.promise;
      await page.unroute(url);
    },
  };
}

/** Watches the PATCHes of `key` the page has out, and answers a wait for a quiet window of two
 *  seconds with none out: a card's late place goes within a moment of its change's landing, so a
 *  row that waits for the window reads Dispatch as that place left it, whether it wrote or not. */
function patchesQuiet(page: Page, key: string): () => Promise<void> {
  let out = 0;
  let movedAt = Date.now();
  const isPatch = (request: Request) =>
    request.method() === "PATCH" && new URL(request.url()).pathname === `/api/v1/issues/${key}`;
  const ended = (request: Request) => {
    if (!isPatch(request)) return;
    out -= 1;
    movedAt = Date.now();
  };
  page.on("request", (request) => {
    if (!isPatch(request)) return;
    out += 1;
    movedAt = Date.now();
  });
  page.on("requestfinished", ended);
  page.on("requestfailed", ended);
  return () =>
    expect.poll(() => out === 0 && Date.now() - movedAt > 2_000, { timeout: 15_000 }).toBe(true);
}

/** The lane drop `laneDropLeftOut` leaves a row at, once its question has closed. */
interface LaneDropLeftOut {
  readonly card: Locator;
  readonly cell: Locator;
  readonly change: HeldChange;
  readonly p0Backlog: Locator;
  readonly patches: KeyedWrite<unknown>[];
  readonly quiet: () => Promise<void>;
  readonly tree: SeededTree;
}

/**
 * The lane drop the five rows below begin with, its question closed while its chosen change is
 * out: the P0 lane's anchor and the tree `name`, with `seeded` run on that tree before the board
 * loads for a row that seeds more; that tree's parent's chosen change held at the route
 * (`holdChosenChange`); the board with Show lanes; the parent's card dragged from the No priority
 * lane into the P0 lane's Backlog; Move them with it, which puts the change out; and Escape once
 * the question says Saving…, which closes it while the change is still held. Answers that card,
 * the cell of the No priority lane it is drawn in, the held change, the P0 lane's Backlog it was
 * dropped in, the card's PATCHes from before the board loaded (`watchWrites`), a wait for a
 * window with none of them out (`patchesQuiet`) and the tree.
 */
async function laneDropLeftOut(
  page: Page,
  name: string,
  seeded?: (tree: SeededTree) => Promise<void>
): Promise<LaneDropLeftOut> {
  await createProject({ key: "CORE", name: "Core" });
  // The P0 lane is drawn for the issue in it.
  const anchor = await createIssue({ project: "CORE", title: "P0 anchor" });
  await patchIssue(anchor.key, { priority: 0, status: "todo" });
  const tree = await seedTree(name);
  await seeded?.(tree);
  const parent = tree.parent.key;
  await page.setViewportSize({ width: 1920, height: 900 });
  // The chosen change, which is no dry run, waits at the route until the row lets it through.
  const change = await holdChosenChange(page, parent);
  const patches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
  const quiet = patchesQuiet(page, parent);
  await page.goto("/projects/CORE");
  await page.getByRole("button", { name: "Board", exact: true }).click();
  await page.getByRole("button", { name: "Show lanes" }).click();
  const cell = page
    .getByRole("region", { name: "No priority lane" })
    .getByRole("region", { name: "In progress", exact: true });
  const card = cell.getByRole("article", { name: `${parent} ${tree.parent.title}` });
  const p0Backlog = page
    .getByRole("region", { name: "P0 lane" })
    .getByRole("region", { name: "Backlog", exact: true });
  await mouseDrag(page, card, p0Backlog);
  const shelving = question(page, parent, "backlog");
  await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
  await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
  // Escape closes the question while the change is out, and the change goes on.
  await page.keyboard.press("Escape");
  await expect(shelving).toHaveCount(0);
  return { card, cell, change, p0Backlog, patches, quiet, tree };
}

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
// of the card (`boardMovesOf(client).isNewest`, features/project/board-drop.ts): its PATCH of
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
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Refused");
  const parent = tree.parent.key;
  const lone = await createIssue({ project: "CORE", title: "Lone card" });
  await patchIssue(lone.key, { status: "todo" });
  const refusal = "The status change was refused.";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    const loneSaves = await holdIssuePatches(page, lone.key);
    const listReads = logReads(page, listRead("project", "CORE"));
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board", exact: true }).click();
    const inProgress = page.getByRole("region", { name: "In progress", exact: true });
    await mouseDrag(
      page,
      inProgress.getByRole("article", { name: `${parent} ${tree.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    const shelving = question(page, parent, "backlog");
    await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(shelving).toHaveCount(0);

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
    await navigateInApp(page, "/");
    await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Project board" })).toHaveCount(0);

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
      patches
        .map(({ input }) => input)
        .filter(
          (input) =>
            typeof input === "object" && input !== null && ("rank" in input || "priority" in input)
        ),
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
      patches
        .map(({ input }) => input)
        .filter(
          (input) =>
            typeof input === "object" && input !== null && ("rank" in input || "priority" in input)
        ),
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

// The question gives the focus back to the control the reader came from as it closes
// (`ParentStatusDialog`), and it closes while a chosen change is out too: the reader presses Close
// with the change held at the route, and the focus goes back to Close issue, from which the
// question opened, rather than to the page's body. The focus assertion fails where the focus
// drops onto the body as the question closes, whichever way out the reader takes.
// SLOW(>=2s): a seeded tree of four issues, the question's dry runs, and the held change's landing.
test("parent-status-choice: Close while the chosen change is out gives the focus back to Close issue", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Focus");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await page.goto(`/issues/${parent}`);
    await expect(page.getByRole("heading", { level: 1, name: tree.parent.title })).toBeVisible();
    const closeIssue = page.getByRole("button", { name: "Close issue", exact: true });
    await closeIssue.click();
    const closing = question(page, parent, "done");
    await closing.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(closing.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    await closing.getByRole("button", { exact: true, name: WAY_OUT_LABELS.close }).click();
    await expect(closing).toHaveCount(0);
    await expect(closeIssue, "the focus dropped onto the page's body").toBeFocused();
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("done");
  } finally {
    await context.close();
  }
});

/** Which way out of the question a focus row below takes: the two that close it before any
 *  choice, which write nothing, and the three that close it while the chosen change is out. */
type FocusWayOut = "keep" | "cancel" | "escape" | "backdrop" | "close";

/** Every way out of the question. */
const WAYS_OUT: readonly FocusWayOut[] = ["keep", "cancel", "escape", "backdrop", "close"];

/** Whether `way` is taken after a choice, so it closes the question with that chosen change out
 *  and leaves it going. The other two are taken before any choice: they write nothing and leave
 *  the issue and the page as they were. */
function leavesChangeOut(way: FocusWayOut): boolean {
  return way !== "keep" && way !== "cancel";
}

/** What each way out is called in a row's message, so a failure says which one dropped the
 *  focus. */
const wayOutSaid: Readonly<Record<FocusWayOut, string>> = {
  backdrop: "the backdrop while the chosen change is out",
  cancel: `${WAY_OUT_LABELS.cancel} before a choice`,
  close: `${WAY_OUT_LABELS.close} while the chosen change is out`,
  escape: "Escape while the chosen change is out",
  keep: `${WAY_OUT_LABELS.keep} before a choice`,
};

/**
 * Takes `way` out of `dialog`, the question of a move whose chosen change is held at the route
 * (`holdChosenChange`). Keep as it is and Cancel close it before any choice, so nothing is
 * written; Escape, the backdrop and Close close it once the chosen change `choice` names is out
 * and still held. The backdrop is the sheet the question draws under itself (`ParentStatusDialog`,
 * `fixed inset-0 z-40`), pressed at its own top left corner, which is outside the dialog's box.
 */
async function leaveQuestion(
  page: Page,
  dialog: Locator,
  way: FocusWayOut,
  choice: string
): Promise<void> {
  if (way === "keep" || way === "cancel") {
    const label = way === "keep" ? WAY_OUT_LABELS.keep : WAY_OUT_LABELS.cancel;
    await dialog.getByRole("button", { exact: true, name: label }).click();
    return;
  }
  await dialog.getByRole("button", { exact: true, name: choice }).click();
  await expect(dialog.getByRole("button", { exact: true, name: "Saving…" })).toBeVisible();
  if (way === "escape") {
    await page.keyboard.press("Escape");
  } else if (way === "backdrop") {
    await page.locator("div.fixed.inset-0.z-40").click({ position: { x: 4, y: 4 } });
  } else {
    await dialog.getByRole("button", { exact: true, name: WAY_OUT_LABELS.close }).click();
  }
}

/** Opens `issue`'s page, drawn far enough for the header's controls to be there. */
async function openIssuePage(page: Page, issue: Issue): Promise<void> {
  await page.goto(`/issues/${issue.key}`);
  await expect(page.getByRole("heading", { level: 1, name: issue.title })).toBeVisible();
}

/** The new issue page's Issue actions control, which opens its one group of actions. The header
 *  it stands in holds the status select and the question a status write of either asks
 *  (`features/issue-page/IssueHeader.tsx`). */
function issueActions(page: Page): Locator {
  return page.getByTestId("issue-header").getByRole("button", {
    exact: true,
    name: CONTROL_LABELS.issue_actions,
  });
}

/** Opens `issue`'s new page at the address that draws it for a reader who has not turned it on
 *  (`?issue_page=new`), drawn far enough for the header's controls to be there. */
async function openNewIssuePage(page: Page, issue: Issue): Promise<void> {
  await gotoIssue(page, `/issues/${issue.key}?issue_page=new`);
  await expect(issueActions(page)).toBeVisible();
}

/** Opens the new page's Issue actions group and presses the action `id` in it, as a reader does,
 *  and answers the group's own control. The group closes under that press and hands the focus to
 *  that control before the action runs (`features/issue-page/IssueActionsMenu.tsx`), so the
 *  question the action asks opens from it. */
async function pressIssueAction(page: Page, id: "close" | "reopen"): Promise<Locator> {
  const control = issueActions(page);
  await control.click();
  await page.locator(`button[data-issue-action="${id}"]`).click();
  return control;
}

/** Runs the palette's row `label` on `page`: `$mod+k` opens the bar, the row's own words find it
 *  among the Actions, and Enter runs it. The bar gives the focus back to whatever held it as it
 *  opened and goes, and the row runs after that (`SearchPalette.tsx`). */
async function runPaletteRow(page: Page, label: string): Promise<void> {
  await page.keyboard.press("Control+k");
  await page.getByRole("combobox", { name: "Search" }).fill(label);
  await expect(
    page
      .getByRole("dialog", { name: "Search" })
      .getByRole("group", { name: "Actions" })
      .getByRole("option", { name: label })
  ).toBeVisible();
  await page.keyboard.press("Enter");
}

/** One focus row: the control the question is opened from, named as the row's title names it;
 *  the choice a way out taken after a choice answers the question with; the ways out the row
 *  takes; how it seeds an issue the question is asked of, named for `name`; how it opens that
 *  question from the control, which it answers with both; and the row's budget, which holds its
 *  whole run of the ways out. A row whose question something other than the control itself opens
 *  - the palette's row for the same move - names that in `openedBy`, which its title reads. */
interface FocusRow {
  readonly choice: string;
  readonly control: string;
  readonly open: (page: Page, opened: Issue) => Promise<{ control: Locator; dialog: Locator }>;
  /** What opened the question, where the control itself did not: the row's title names it, so
   *  two rows that watch one control are told apart by what opened the question. */
  readonly openedBy?: string;
  /** How the row loads the page it opens the question from, where that is not today's issue
   *  page: the new page's own address (`openNewIssuePage`). */
  readonly openPage?: (page: Page, opened: Issue) => Promise<void>;
  readonly seed: (name: string) => Promise<Issue>;
  readonly timeout: number;
  readonly ways: readonly FocusWayOut[];
}

/** The title `row` runs under: what opened the question, where that was not the control itself
 *  (`openedBy`), and the control every way out gives the focus back to. */
function focusRowTitle(row: FocusRow): string {
  const opened =
    row.openedBy === undefined ? "the question" : `the question ${row.openedBy} opened`;
  return `parent-status-choice: every way out of ${opened} gives the focus back to ${row.control}`;
}

/**
 * One way out, on a `page` already loaded on `opened`: `row.open` opens the question from the
 * control it answers, and `way` closes it. Asserts that the control keeps the focus, which is
 * what each row below proves.
 */
async function focusAfterWayOut(
  page: Page,
  row: FocusRow,
  way: FocusWayOut,
  opened: Issue
): Promise<void> {
  const { control, dialog } = await row.open(page, opened);
  await expect(dialog).toBeVisible();
  await leaveQuestion(page, dialog, way, row.choice);
  await expect(dialog).toHaveCount(0);
  await expect(
    control,
    `${wayOutSaid[way]}: the focus did not come back to ${row.control}`
  ).toBeFocused();
}

/** A done child under a done parent: reopening the child is a move Dispatch's rule stops, since
 *  it would leave the parent done over an open child, so the question offers moving that parent
 *  into work. */
async function seedClosedUnderDone(name: string): Promise<Issue> {
  const parent = await createIssue({ project: "CORE", title: `${name} parent` });
  const child = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: `${name} child`,
  });
  await patchIssue(child.key, { status: "done" });
  await patchIssue(parent.key, { status: "done" });
  return child;
}

const FOCUS_ROWS: readonly FocusRow[] = [
  // Close issue is held while the question is checking, asking and writing, never disabled
  // (`heldPress`, `features/issue/IssueHeader.tsx`), so it keeps the focus the reader's press
  // left on it and the question gives that focus back at every way out, not at Close alone: the
  // two that write nothing - Keep as it is and Cancel - and the two that close the question while
  // the chosen change is out - Escape and the backdrop. Close while the change is out is the row
  // "parent-status-choice: Close while the chosen change is out gives the focus back to Close
  // issue", which this row leaves that way out to. The focus assertion, "the focus dropped onto
  // the page's body", fails for each of the four where Close issue disables itself under the
  // press: Chromium takes the focus off a control that turns disabled, and the question then has
  // nothing to give the focus back to. The row seeds one tree of four issues for the two ways out
  // that write nothing and the first that leaves a change going, and one for the other; both
  // changes chosen are held at the route.
  {
    choice: choiceLabel.include_children,
    control: "Close issue",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Close issue" });
      await control.click();
      return { control, dialog: question(page, opened.key, "done") };
    },
    seed: async (name) => (await seedTree(`Close ${name}`)).parent,
    timeout: 90_000,
    ways: WAYS_OUT.filter((way) => way !== "close"),
  },
  // The status select is held while the question is checking, asking and writing -
  // `aria-disabled` and a pick that writes nothing - never disabled, so the question gives the
  // focus back to it at every way out. The focus assertion fails for each way out where the
  // select disables itself under the pick, which drops a keyboard reader's focus onto the page's
  // body. The row seeds one tree of four issues for the two ways out that write nothing and the
  // first that leaves a change going, and one for each of the other two; every change chosen is
  // held at the route.
  {
    choice: choiceLabel.include_children,
    control: "the status select",
    open: async (page, opened) => {
      const control = page.getByRole("combobox", { exact: true, name: "Status" });
      await control.focus();
      await control.selectOption("backlog");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    seed: async (name) => (await seedTree(`Pick ${name}`)).parent,
    timeout: 120_000,
    ways: WAYS_OUT,
  },
  // Reopen, the closed issue's one way back, is held the same way as Close issue, so the question
  // a reopen asks - its parent is done, and would be left done over an open child - gives the
  // focus back to Reopen at every way out. The focus assertion fails for each way out where
  // Reopen disables itself under the press. The row seeds one pair for the two ways out that
  // write nothing and the first that leaves a change going, and one for each of the other two;
  // every change chosen is held at the route.
  {
    choice: choiceLabel.include_parent,
    control: "Reopen",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Reopen issue" });
      await control.click();
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    seed: (name) => seedClosedUnderDone(`Reopen ${name}`),
    timeout: 120_000,
    ways: WAYS_OUT,
  },
  // The palette's Close issue row runs with the palette gone and the focus wherever the palette
  // gave it back - on no control, where the reader opened the palette from the page itself - so
  // the row hands the focus to the header's Close issue before it asks (`openFromControl`,
  // `features/issue/IssueHeader.tsx`), and the question gives it back there at every way out.
  // Close while the change is out is the row "parent-status-choice: Close while a change chosen
  // from the palette's Close issue is out gives the focus back to Close issue", which this row
  // leaves that way out to. The focus assertion, "the focus dropped onto the page's body", fails
  // for each of the four where the row asks with the focus still on the body: the question
  // records no opener then and leaves the focus where it found it. The row seeds one tree of
  // four issues for the two ways out that write nothing and the first that leaves a change
  // going, and one for the other; both changes chosen are held at the route.
  {
    choice: choiceLabel.include_children,
    control: "Close issue",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Close issue" });
      await runPaletteRow(page, "Close issue");
      return { control, dialog: question(page, opened.key, "done") };
    },
    openedBy: "the palette's Close issue",
    seed: async (name) => (await seedTree(`Palette ${name}`)).parent,
    timeout: 120_000,
    ways: WAYS_OUT.filter((way) => way !== "close"),
  },
  // The palette's Reopen issue row, the same way: it hands the focus to the header's Reopen, the
  // closed issue's one way back, before it asks the question its parent being done raises. The
  // focus assertion fails for each way out where the row asks with the focus on the page's body.
  // The row seeds one closed issue under a done parent for the two ways out that write nothing
  // and the first that leaves a change going, and one for each of the other two; every change
  // chosen is held at the route.
  {
    choice: choiceLabel.include_parent,
    control: "Reopen",
    open: async (page, opened) => {
      const control = page.getByRole("button", { exact: true, name: "Reopen issue" });
      await runPaletteRow(page, "Reopen issue");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    openedBy: "the palette's Reopen issue",
    seed: (name) => seedClosedUnderDone(`Palette reopen ${name}`),
    timeout: 150_000,
    ways: WAYS_OUT,
  },
  // The new page's status select is held while the question is checking, asking and writing:
  // only a closed issue disables it (`features/issue-page/IssuePropertiesRow.tsx`), since the
  // browser takes the focus off a control that turns disabled. So the pick leaves the focus on
  // the select, and the question gives it back there at every way out. The focus assertion fails
  // for each way out where the select disables itself under the pick: the question then opens
  // from the page's body, and the header's keeper lands the reader on Issue actions
  // (`HEADER_FOCUS_FALLBACKS`, `features/issue-page/IssueHeader.tsx`) rather than on the select.
  // The row seeds one tree of four issues for the two ways out that write nothing and the first
  // that leaves a change going, and one for each of the other two; every change chosen is held
  // at the route.
  {
    choice: choiceLabel.include_children,
    control: "the new page's status select",
    open: async (page, opened) => {
      const control = page.getByTestId("issue-header").getByRole("combobox", {
        exact: true,
        name: PROPERTY_LABELS.status,
      });
      await control.focus();
      await control.selectOption("backlog");
      return { control, dialog: question(page, opened.key, "backlog") };
    },
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Pick ${name}`)).parent,
    timeout: 150_000,
    ways: WAYS_OUT,
  },
  // Close issue stands in the new page's one group of actions, which closes under the press and
  // hands the focus to its own control, Issue actions, before the action runs
  // (`features/issue-page/IssueActionsMenu.tsx`): the pressed action is hidden with the closed
  // group, so Issue actions is the control the question opens from and gives the focus back to
  // at every way out. Where the question gives it back to nothing, the header's keeper lands the
  // reader on that same control (`HEADER_FOCUS_FALLBACKS`,
  // `features/issue-page/IssueHeader.tsx`), save after a press on the backdrop, which is the
  // reader putting the focus on the page and no loss the keeper owes them. The focus assertion
  // fails for each way out where the question leaves the focus on the page's body. The row seeds
  // one tree of four issues for the two ways out that write nothing and the first that leaves a
  // change going, and one for each of the other two; every change chosen is held at the route.
  {
    choice: choiceLabel.include_children,
    control: "the new page's Issue actions",
    open: async (page, opened) => ({
      control: await pressIssueAction(page, "close"),
      dialog: question(page, opened.key, "done"),
    }),
    openedBy: "the new page's Issue actions Close issue",
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Group ${name}`)).parent,
    timeout: 150_000,
    ways: WAYS_OUT,
  },
  // Reopen into Backlog, the closed issue's one way back, stands in the same group and is
  // pressed the same way, and the question a reopen asks - its parent is done, and would be left
  // done over an open child - gives the focus back to Issue actions at every way out. The focus
  // assertion fails for each way out where the question leaves the focus on the page's body. The
  // row seeds one closed issue under a done parent for the two ways out that write nothing and
  // the first that leaves a change going, and one for each of the other two; every change chosen
  // is held at the route.
  {
    choice: choiceLabel.include_parent,
    control: "the new page's Issue actions",
    open: async (page, opened) => ({
      control: await pressIssueAction(page, "reopen"),
      dialog: question(page, opened.key, "backlog"),
    }),
    openedBy: "the new page's Issue actions Reopen into Backlog",
    openPage: openNewIssuePage,
    seed: (name) => seedClosedUnderDone(`Back ${name}`),
    timeout: 150_000,
    ways: WAYS_OUT,
  },
  // The new page's palette Close issue row runs with the palette gone and the focus wherever the
  // palette gave it back, which is nowhere at all where the reader opened the palette from the
  // page itself. So the row hands the focus to the control that opens the Issue actions group,
  // where Close issue stands, before it asks (`openFromControl`, `moveControl`,
  // `features/issue-page/useIssuePalette.ts`); never to the action's own button, which takes a
  // press only while that group is open and which the question hides, since the question's own
  // focus closes the group behind it. The question gives the focus back to the group's control
  // at every way out. The focus assertion fails for each way out where the row asks with the
  // focus still on the body: the question records no opener then and leaves the reader on the
  // page's body. The header's keeper does not stand in for the hand-off, since it leaves a focus
  // the reader's own press put on the page (`pressedOntoPage`, `focus-keeper.ts`) and a press on
  // the backdrop is one. The row seeds one tree of four issues for the two ways out that write
  // nothing and the first that leaves a change going, and one for each of the other two; every
  // change chosen is held at the route.
  {
    choice: choiceLabel.include_children,
    control: "the new page's Issue actions",
    open: async (page, opened) => {
      await runPaletteRow(page, "Close issue");
      return { control: issueActions(page), dialog: question(page, opened.key, "done") };
    },
    openedBy: "the new page's palette Close issue",
    openPage: openNewIssuePage,
    seed: async (name) => (await seedTree(`Bar ${name}`)).parent,
    timeout: 150_000,
    ways: WAYS_OUT,
  },
  // The new page's palette Reopen issue row, the same way: it hands the focus to the control
  // that opens the Issue actions group, where Reopen into Backlog stands, before it asks the
  // question its parent being done raises. The focus assertion fails for each way out where the
  // row asks with the focus on the page's body. The row seeds one closed issue under a done
  // parent for the two ways out that write nothing and the first that leaves a change going, and
  // one for each of the other two; every change chosen is held at the route.
  {
    choice: choiceLabel.include_parent,
    control: "the new page's Issue actions",
    open: async (page, opened) => {
      await runPaletteRow(page, "Reopen issue");
      return { control: issueActions(page), dialog: question(page, opened.key, "backlog") };
    },
    openedBy: "the new page's palette Reopen issue",
    openPage: openNewIssuePage,
    seed: (name) => seedClosedUnderDone(`Band ${name}`),
    timeout: 150_000,
    ways: WAYS_OUT,
  },
];

for (const row of FOCUS_ROWS) {
  // SLOW(>=2s): one seeded issue for the ways out that write nothing and the first that leaves a
  // change going, and one for each way out after that - what each row seeds stands beside its
  // entry above - each with the question's dry runs, and every held change's landing.
  test(focusRowTitle(row), async ({ browser }) => {
    test.setTimeout(row.timeout);
    await createProject({ key: "CORE", name: "Core" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1920, height: 900 });
      // Keep as it is and Cancel close the question before any choice, so they leave the seeded
      // issue and the page as they were: they share one seeding and one load, the second of them
      // opens the question again on that issue, and so does the first way out that leaves a
      // change going, below.
      const kept = await row.seed("kept");
      await (row.openPage ?? openIssuePage)(page, kept);
      for (const way of row.ways.filter((each) => !leavesChangeOut(each))) {
        await focusAfterWayOut(page, row, way, kept);
      }
      // Escape, the backdrop and Close leave the chosen change going, and it writes the issue.
      // The first of them takes the issue and the page the two above left as they were, with its
      // change held at the route; each way out after that takes an issue of its own, that change
      // held, and a load of the page.
      for (const [taken, way] of row.ways.filter(leavesChangeOut).entries()) {
        const opened = taken === 0 ? kept : await row.seed(way);
        const change = await holdChosenChange(page, opened.key);
        if (taken > 0) await (row.openPage ?? openIssuePage)(page, opened);
        await focusAfterWayOut(page, row, way, opened);
        change.land();
        await change.release();
      }
    } finally {
      await context.close();
    }
  });
}

// The palette's Close issue row opens the question too, and the palette goes as it runs the row,
// so the question has no palette to give the focus back to: it gives it to Close issue, the
// header's own control for the same move. Here the reader opens the palette, enters Close issue,
// chooses Move them with it and presses Close while the change is held at the route. The focus
// assertion fails where the focus drops onto the page's body, as it does after every way out of
// a question the palette opened.
// SLOW(>=2s): a seeded tree of four issues, the question's dry runs, and the held change's landing.
test("parent-status-choice: Close while a change chosen from the palette's Close issue is out gives the focus back to Close issue", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree("Palette");
  const parent = tree.parent.key;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1920, height: 900 });
    const change = await holdChosenChange(page, parent);
    await page.goto(`/issues/${parent}`);
    await expect(page.getByRole("heading", { level: 1, name: tree.parent.title })).toBeVisible();
    await page.keyboard.press("Control+k");
    await page.getByRole("combobox", { name: "Search" }).fill("Close issue");
    await expect(
      page
        .getByRole("dialog", { name: "Search" })
        .getByRole("group", { name: "Actions" })
        .getByRole("option", { name: "Close issue" })
    ).toBeVisible();
    await page.keyboard.press("Enter");
    const closing = question(page, parent, "done");
    await closing.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
    await expect(closing.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
    await closing.getByRole("button", { exact: true, name: WAY_OUT_LABELS.close }).click();
    await expect(closing).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Close issue", exact: true }),
      "the focus dropped onto the page's body"
    ).toBeFocused();
    change.land();
    await expect.poll(async () => (await getIssue(parent)).status).toBe("done");
  } finally {
    await context.close();
  }
});

/** One board focus row: what made the move the rule's question stopped, the board it was made
 *  on, and the row's budget, which holds its whole run of the ways out. Each row moves a card
 *  from Todo to Backlog, a move Dispatch's rule stops while an issue under that card is in
 *  work. */
interface BoardFocusRow {
  /** Whether the board is drawn with Show lanes on: the drop by pointer aims at a cell of the
   *  P0 lane, and the move by key is made on the flat board. */
  readonly lanes: boolean;
  /** What made the move, as the row's title names it. */
  readonly made: string;
  /** Moves `card`, the card of the seeded parent, into Backlog. */
  readonly move: (page: Page, card: Locator) => Promise<void>;
  /** The one word the row's seeded issues are named for. Dispatch refuses a create whose title
   *  shares four terms with an issue of the project as a possible duplicate, so each way out's
   *  tree is told from the others by this word and the way's own, and by nothing longer. */
  readonly seeded: string;
  readonly timeout: number;
}

/** The title `row` runs under: what made the move whose question the ways out close, and the
 *  card every one of them gives the focus back to. */
function boardFocusRowTitle(row: BoardFocusRow): string {
  return `parent-status-choice: every way out of the question ${row.made} opened gives the focus back to the card`;
}

/** A parent in Todo with open issues two levels under it, named for `name`: one move of that
 *  parent to Backlog - dropped into a Backlog cell, or moved there by the board's own key - is a
 *  move Dispatch's rule stops, since a child of it is in work. */
async function seedBoardTree(name: string): Promise<Issue> {
  return (await seedTree(name, "todo")).parent;
}

/** Opens CORE's board, with the lanes on where the row is drawn with them. The board keeps the
 *  reader's choice of lanes (`project.board-lanes`, `features/project/ProjectPage.tsx`), so a
 *  later load of it draws them on already and its one control reads Hide lanes. */
async function openBoard(page: Page, lanes: boolean): Promise<void> {
  await page.goto("/projects/CORE");
  await page.getByRole("button", { exact: true, name: "Board" }).click();
  if (!lanes) return;
  const show = page.getByRole("button", { exact: true, name: "Show lanes" });
  const hide = page.getByRole("button", { exact: true, name: "Hide lanes" });
  const lanesOn = await settledState("the board's lanes control", [
    ["on", hide],
    ["off", show],
  ]);
  if (lanesOn === "off") await show.click();
  await expect(hide).toBeVisible();
}

/**
 * One way out, on a board already drawn: `row.move` moves `opened`'s card to Backlog, which asks
 * the question, and `way` closes it. Asserts that the focus is back in the card the reader
 * moved - on the card itself, or on a control inside it, which is where the press that moved it
 * left the focus (`focusAfterMove`, `features/project/IssueBoard.tsx`) - and not on the page's
 * body, which matches neither. That is what each board row below proves.
 */
async function boardFocusAfterWayOut(
  page: Page,
  row: BoardFocusRow,
  way: FocusWayOut,
  opened: Issue
): Promise<void> {
  const card = page.locator(`[data-board-card="${opened.key}"]`);
  await expect(card).toBeVisible();
  await row.move(page, card);
  const dialog = question(page, opened.key, "backlog");
  await expect(dialog).toBeVisible();
  await leaveQuestion(page, dialog, way, choiceLabel.include_children);
  await expect(dialog).toHaveCount(0);
  await expect(
    page.locator(
      `[data-board-card="${opened.key}"]:focus, [data-board-card="${opened.key}"] :focus`
    ),
    `${wayOutSaid[way]}: the focus did not come back to the card`
  ).toHaveCount(1);
}

const BOARD_FOCUS_ROWS: readonly BoardFocusRow[] = [
  // A card pressed with the mouse takes the focus as the press goes down - it is the drag's own
  // activator and takes the focus like any other target (`IssueCard`, tabIndex -1) - so the drop
  // is made with the focus in the card, and the question the rule's refusal raises opens from
  // there and gives the focus back there at every way out. The card is drawn where it stood
  // until a chosen change lands, so there is a card to come back to. The focus assertion fails
  // for each way out where the question leaves the focus on the page's body: the board draws no
  // keeper of its own, so nothing else would put the reader back in the card they moved, and
  // the board's keys reach no card from the body.
  {
    lanes: true,
    made: "a board drop by pointer",
    move: (page, card) =>
      mouseDrag(
        page,
        card,
        page
          .getByRole("region", { name: "P0 lane" })
          .getByRole("region", { exact: true, name: "Backlog" })
      ),
    seeded: "Drag",
    timeout: 240_000,
  },
  // The board's own keyboard move - `Shift+H`, the previous status - is made from the focused
  // card, and the question opens from that card the same way. The focus assertion fails for each
  // way out where the question leaves the focus on the page's body, from which the next
  // `Shift+H` would move nothing.
  {
    lanes: false,
    made: "a board move by key",
    move: async (page, card) => {
      await card.focus();
      await page.keyboard.press("Shift+H");
    },
    seeded: "Keys",
    timeout: 180_000,
  },
];

for (const row of BOARD_FOCUS_ROWS) {
  // SLOW(>=2s): one seeded tree of five issues for the ways out that write nothing and the first
  // that leaves a change going, and one for each way out after that, each with a load of the
  // board, the move's dry runs and every held change's landing.
  test(boardFocusRowTitle(row), async ({ browser }) => {
    test.setTimeout(row.timeout);
    await createProject({ key: "CORE", name: "Core" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1920, height: 900 });
      // The P0 lane is drawn for the issue in it, which the drop by pointer aims at.
      if (row.lanes) {
        const anchor = await createIssue({ project: "CORE", title: "P0 anchor" });
        await patchIssue(anchor.key, { priority: 0, status: "todo" });
      }
      // Keep as it is and Cancel close the question before any choice, so the card is left where
      // it stood and nothing is written: they share one seeding and one load of the board with
      // the first way out that leaves a change going, below.
      const kept = await seedBoardTree(`${row.seeded} kept`);
      await openBoard(page, row.lanes);
      for (const way of WAYS_OUT.filter((each) => !leavesChangeOut(each))) {
        await boardFocusAfterWayOut(page, row, way, kept);
      }
      // Escape, the backdrop and Close leave the chosen change going, and it writes the issues.
      // The first of them takes the tree and the board the two above left as they were, with its
      // change held at the route; each way out after that takes a tree of its own, that change
      // held, and a load of the board.
      for (const [taken, way] of WAYS_OUT.filter(leavesChangeOut).entries()) {
        const opened = taken === 0 ? kept : await seedBoardTree(`${row.seeded} ${way}`);
        const change = await holdChosenChange(page, opened.key);
        if (taken > 0) await openBoard(page, row.lanes);
        await boardFocusAfterWayOut(page, row, way, opened);
        change.land();
        await change.release();
      }
    } finally {
      await context.close();
    }
  });
}
