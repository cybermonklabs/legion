/** What the rows of the rule's question read: the tree a question is asked of, the question
 *  itself and what each choice says, the chosen change held at the route, the board's opening,
 *  and the drops on the board, with its lanes and without, that leave a question closed with its
 *  change still out. `parent-status-choice.e2e.ts` drives the moves the question stops and
 *  `parent-status-focus.e2e.ts` the focus every way out of it gives back, so each takes this one
 *  body; this module holds no row. */

import { expect, type Locator, type Page, type Request } from "@playwright/test";

import type { Issue, StatusChangeEntry, StatusChangeInput } from "../web/src/api/types";
import type { ParentStatusOption } from "../web/src/features/issue/parent-status/useParentStatusMove";
import { statusText } from "../web/src/features/project/board-model";
import {
  changeIssueStatus,
  createIssue,
  createProject,
  getIssue,
  listIssues,
  patchIssue,
} from "./api";
import { mouseDrag } from "./board-drag";
import { type KeyedWrite, watchWrites } from "./keyed-writes";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";

/** What each choice's button says (`CHOICE_LABELS`, ParentStatusDialog.tsx), as a person reads
 *  it and clicks it. */
export const choiceLabel: Readonly<Record<ParentStatusOption, string>> = {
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
 *  left in work, or in `parentStatus` where the caller names another: the board's rows seed it in
 *  Todo, one status away from the Backlog they move it to. Each create skips Dispatch's duplicate
 *  check (`force`), so a row may seed more than one tree. */
export async function seedTree(name: string, parentStatus = "in_progress"): Promise<SeededTree> {
  const parent = await createIssue({ force: true, project: "CORE", title: `${name} parent` });
  const working = await createIssue({
    force: true,
    parent: parent.key,
    project: "CORE",
    title: `${name} child in todo`,
  });
  const grandchild = await createIssue({
    force: true,
    parent: working.key,
    project: "CORE",
    title: `${name} grandchild`,
  });
  const waiting = await createIssue({
    force: true,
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
export async function standing(keys?: readonly string[]): Promise<Record<string, Standing>> {
  const issues = await listIssues("CORE");
  return Object.fromEntries(
    issues
      .filter((issue) => keys === undefined || keys.includes(issue.key))
      .map((issue) => [issue.key, { parent: issue.parent, status: issue.status }])
  );
}

/** Whether a body the page sent to the status-change route is one. */
export function isStatusChange(body: unknown): body is StatusChangeInput {
  return typeof body === "object" && body !== null && "status" in body;
}

/** The status changes of `posts` that are no dry run: what the page wrote, not what it checked. */
export function madeChanges(posts: readonly KeyedWrite<StatusChangeInput>[]): StatusChangeInput[] {
  return posts.map(({ input }) => input).filter((input) => input.dry_run !== true);
}

/** The bodies of `patches` that carry a card's place - its rank, its lane's priority, or both.
 *  A place goes whole or not at all, so a row that holds a place to going reads this list empty
 *  (`board-place.ts`). */
export function placeBodies(patches: readonly KeyedWrite<unknown>[]): unknown[] {
  return patches
    .map(({ input }) => input)
    .filter(
      (input) =>
        typeof input === "object" && input !== null && ("rank" in input || "priority" in input)
    );
}

/** The question a status write of `key` to `status` asks while Dispatch's rule would refuse it
 *  (`ParentStatusDialog`). */
export function question(page: Page, key: string, status: string): Locator {
  return page.getByRole("dialog", { name: `Move ${key} to ${statusText(status)}?` });
}

/** One issue as a choice's list says the change leaves it (`entryText`, ParentStatusDialog.tsx). */
export function entryLine(entry: Pick<StatusChangeEntry, "key" | "parent" | "status">): string {
  const parent = entry.parent === null ? "no parent" : `under ${entry.parent}`;
  return `${entry.key}: ${statusText(entry.status)}, ${parent}`;
}

/** `lines` in one order, so two lists are compared for what they hold. */
export function sorted(lines: readonly string[]): string[] {
  return [...lines].sort();
}

/**
 * Holds `dialog`, the question of `key`'s move to `status`, to what Dispatch says of that move
 * now: it names `holders` as the issues that stop the move, each with its relation to `key` and
 * its status; it offers `options` and no other choice; and under each choice it lists what the
 * test's own call of the API's dry run of that option answers. Answers those dry runs' entries.
 */
export async function expectQuestion(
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
export async function holdChosenChange(page: Page, key: string): Promise<HeldChange> {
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

/** Opens CORE's board, with the lanes on where `lanes` asks for them. The board keeps the
 *  reader's choice of lanes (`project.board-lanes`, `features/project/ProjectPage.tsx`), so a
 *  later load of it draws them on already and its one control reads Hide lanes. */
export async function openBoard(page: Page, lanes: boolean): Promise<void> {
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

/** A lone card in Todo, with no parent and no child, which a row moves while a question has closed
 *  with its chosen change out. */
export async function seedLoneCard(): Promise<Issue> {
  const lone = await createIssue({ project: "CORE", title: "Lone card" });
  await patchIssue(lone.key, { status: "todo" });
  return lone;
}

/** The reader leaves the board for the Inbox, so no board is drawn when a write still out is
 *  answered. */
export async function leaveBoardForInbox(page: Page): Promise<void> {
  await navigateInApp(page, "/");
  await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Project board" })).toHaveCount(0);
}

/** The tail every drop that leaves its question closed ends with: the parent `parent`'s card
 *  dragged onto `backlog` - at its middle, or `yOffset` below its top - the choice `choice` (Move
 *  them with it, unless a row names another), which puts the chosen change out, and Escape once
 *  the question says Saving…, which closes it while that change is still held at the route. */
export async function dropIntoBacklogLeftOut(
  page: Page,
  parent: string,
  card: Locator,
  backlog: Locator,
  { choice = choiceLabel.include_children, yOffset }: { choice?: string; yOffset?: number } = {}
): Promise<void> {
  await mouseDrag(page, card, backlog, yOffset);
  const shelving = question(page, parent, "backlog");
  await shelving.getByRole("button", { name: choice, exact: true }).click();
  await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
  // Escape closes the question while the change is out, and the change goes on.
  await page.keyboard.press("Escape");
  await expect(shelving).toHaveCount(0);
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
 * The lane drop the rows of `parent-status-choice.e2e.ts` begin with, its question closed while
 * its chosen change is out: the P0 lane's anchor and the tree `name`, with `seeded` run on that
 * tree before the board loads for a row that seeds more; that tree's parent's chosen change held
 * at the route (`holdChosenChange`); the board with its lanes on (`openBoard`); the parent's card
 * dragged from the No priority lane into the P0 lane's Backlog; Move them with it, which puts the
 * change out; and Escape once the question says Saving…, which closes it while the change is
 * still held. Answers that card, the cell of the No priority lane it is drawn in, the held change,
 * the P0 lane's Backlog it was dropped in, the card's PATCHes from before the board loaded
 * (`watchWrites`), a wait for a window with none of them out (`patchesQuiet`) and the tree.
 */
export async function laneDropLeftOut(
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
  await openBoard(page, true);
  const cell = page
    .getByRole("region", { name: "No priority lane" })
    .getByRole("region", { name: "In progress", exact: true });
  const card = cell.getByRole("article", { name: `${parent} ${tree.parent.title}` });
  const p0Backlog = page
    .getByRole("region", { name: "P0 lane" })
    .getByRole("region", { name: "Backlog", exact: true });
  await dropIntoBacklogLeftOut(page, parent, card, p0Backlog);
  return { card, cell, change, p0Backlog, patches, quiet, tree };
}

/** What `boardDropLeftOut` seeds: the tree, and a lone card in Todo that a row moves once the
 *  question has closed. */
interface BoardDropSeed {
  readonly lone: Issue;
  readonly tree: SeededTree;
}

/** The drop `boardDropLeftOut` leaves a row at, once its question has closed. */
interface BoardDropLeftOut<Watched> extends BoardDropSeed {
  readonly change: HeldChange;
  readonly watched: Watched;
}

/**
 * The drop on the board without its lanes that the rows of `parent-status-choice.e2e.ts` which
 * then move a lone card begin with, its question closed while its chosen change is out: the tree
 * `name` and a lone card in Todo; that tree's parent's chosen change held at the route
 * (`holdChosenChange`), and `watch` run on what was seeded, which sets the row's own watchers,
 * before the board loads; the board as a new reader opens it, without its lanes (`openBoard`);
 * the parent's card dragged from In progress into Backlog; Move them with it, which puts the
 * change out; and Escape once the question says Saving…, which closes it while the change is
 * still held. Answers the tree, the lone card, the held change and what `watch` answered.
 */
export async function boardDropLeftOut<Watched>(
  page: Page,
  name: string,
  watch: (seed: BoardDropSeed) => Promise<Watched>
): Promise<BoardDropLeftOut<Watched>> {
  await createProject({ key: "CORE", name: "Core" });
  const tree = await seedTree(name);
  const lone = await seedLoneCard();
  const parent = tree.parent.key;
  await page.setViewportSize({ width: 1920, height: 900 });
  // The chosen change, which is no dry run, waits at the route until the row lets it through.
  const change = await holdChosenChange(page, parent);
  const watched = await watch({ lone, tree });
  await openBoard(page, false);
  await dropIntoBacklogLeftOut(
    page,
    parent,
    page
      .getByRole("region", { name: "In progress", exact: true })
      .getByRole("article", { name: `${parent} ${tree.parent.title}` }),
    page.getByRole("region", { name: "Backlog", exact: true })
  );
  return { change, lone, tree, watched };
}
