/** What the rows of the rule's question read: the tree a question is asked of, alone or behind a
 *  lone card it is placed before, the question itself and what each choice says, the chosen change
 *  held at the route, the board's opening, the drops on the board, with its lanes and without,
 *  that leave a question closed with its change still out, the writes the tab keeps as a copy of
 *  the tab, an older build of the page and a reload long after their press take them up, and a
 *  second tab whose silent sign-out holds the first tab's writes.
 *  `parent-status-choice.e2e.ts` drives the moves the question stops and
 *  `parent-status-focus.e2e.ts` the focus every way out of it gives back, so each takes this one
 *  body; this module holds no row. */

import { type AddressInfo, createServer, type Socket } from "node:net";

import { type BrowserContext, expect, type Locator, type Page, type Route } from "@playwright/test";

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
 *  A row that checks no place went out reads this list empty. */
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
export interface HeldChange {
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

/** The dry run `holdDryRun` holds at the route: `held` settles once Dispatch has answered it, and
 *  `land` hands that answer to the page. */
interface HeldDryRun {
  readonly held: Promise<void>;
  readonly land: () => void;
}

/** Sends the dry-run `POST` of `key`'s status change to Dispatch as it goes out, under the session
 *  the page has then, and holds Dispatch's answer at the route until the row hands it to the page
 *  (`land`). Only the answer waits: Dispatch refuses a write whose `Dispatch-Login` names another
 *  person than the session's (`refuseChangedLogin`), so a request held past a change of login
 *  would be refused for that alone. */
export async function holdDryRun(page: Page, key: string): Promise<HeldDryRun> {
  const answered = Promise.withResolvers<void>();
  const land = Promise.withResolvers<void>();
  const url = `**/api/v1/issues/${key}/status-change`;
  await page.route(url, async (route: Route) => {
    const request = route.request();
    if (
      request.method() !== "POST" ||
      (request.postDataJSON() as StatusChangeInput).dry_run !== true
    ) {
      return route.fallback();
    }
    const response = await route.fetch();
    answered.resolve();
    await land.promise;
    await route.fulfill({ response });
  });
  return {
    held: answered.promise,
    land: () => land.resolve(),
  };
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

/** A seeded tree and a lone card beside it, with no parent and no child: what
 *  `seedLoneCardBeforeTree` seeds, the lone card in Backlog ranked before every issue of the
 *  tree, and what `boardDropLeftOut` seeds, the lone card in Todo, which a row moves once the
 *  question has closed. */
interface LoneCardAndTree {
  readonly lone: Issue;
  readonly tree: SeededTree;
}

/** A lone card in Backlog, seeded before the tree `name` (`seedTree`), whose parent is in Todo,
 *  so the lone card ranks before every issue of the tree: a drop of the parent onto the top of
 *  the lone card places it at the head of Backlog (`parentRanksFirst`). Fails the row where the
 *  seed does not rank the lone card first. */
export async function seedLoneCardBeforeTree(name: string): Promise<LoneCardAndTree> {
  const lone = await createIssue({ project: "CORE", title: `${name} lone card` });
  await patchIssue(lone.key, { status: "backlog" });
  const tree = await seedTree(name, "todo");
  const [seededLone, ...seededTree] = await Promise.all(
    [lone, tree.parent, tree.working, tree.grandchild, tree.waiting].map(({ key }) => getIssue(key))
  );
  expect(
    seededTree.every((issue) => seededLone.rank < issue.rank),
    "the seed does not rank the lone card before the tree"
  ).toBe(true);
  return { lone, tree };
}

/** Whether Dispatch ranks the parent of `seed`'s tree before its lone card and every other issue
 *  of the tree: at the head of Backlog, where a drop onto the top of the lone card places it. */
export async function parentRanksFirst(seed: LoneCardAndTree): Promise<boolean> {
  const { lone, tree } = seed;
  const [parent, ...others] = await Promise.all(
    [tree.parent, lone, tree.working, tree.grandchild, tree.waiting].map(({ key }) => getIssue(key))
  );
  return others.every((other) => parent.rank < other.rank);
}

/** The reader leaves the board for the Inbox, so no board is drawn when a write still out is
 *  answered. */
export async function leaveBoardForInbox(page: Page): Promise<void> {
  await navigateInApp(page, "/");
  await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
  await expect(page.getByRole("region", { name: "Project board" })).toHaveCount(0);
}

/** The tail every drop that leaves its question closed ends with: the parent `parent`'s card
 *  dragged onto `backlog`, Move them with it chosen, which puts the chosen change out, and Escape
 *  once the question says Saving…, which closes it while that change is still held at the route. */
export async function dropIntoBacklogLeftOut(
  page: Page,
  parent: string,
  card: Locator,
  backlog: Locator
): Promise<void> {
  await mouseDrag(page, card, backlog);
  const shelving = question(page, parent, "backlog");
  await shelving.getByRole("button", { name: choiceLabel.include_children, exact: true }).click();
  await expect(shelving.getByRole("button", { name: "Saving…", exact: true })).toBeVisible();
  // Escape closes the question while the change is out, and the change goes on.
  await page.keyboard.press("Escape");
  await expect(shelving).toHaveCount(0);
}

/** The lane drop `laneDropLeftOut` leaves a row at, once its question has closed. */
interface LaneDropLeftOut {
  readonly change: HeldChange;
  readonly patches: KeyedWrite<unknown>[];
  readonly tree: SeededTree;
}

/**
 * The lane drop the rows of `parent-status-choice.e2e.ts` begin with, its question closed while
 * its chosen change is out: the P0 lane's anchor and the tree `name`; that tree's parent's chosen
 * change held at the route (`holdChosenChange`); the board with its lanes on (`openBoard`); the
 * parent's card dragged from the No priority lane into the P0 lane's Backlog; Move them with it,
 * which puts the change out; and Escape once the question says Saving…, which closes it while the
 * change is still held. Answers the held change, the card's PATCHes from before the board loaded
 * (`watchWrites`) and the tree.
 */
export async function laneDropLeftOut(page: Page, name: string): Promise<LaneDropLeftOut> {
  await createProject({ key: "CORE", name: "Core" });
  // The P0 lane is drawn for the issue in it.
  const anchor = await createIssue({ project: "CORE", title: "P0 anchor" });
  await patchIssue(anchor.key, { priority: 0, status: "todo" });
  const tree = await seedTree(name);
  const parent = tree.parent.key;
  await page.setViewportSize({ width: 1920, height: 900 });
  // The chosen change, which is no dry run, waits at the route until the row lets it through.
  const change = await holdChosenChange(page, parent);
  const patches = watchWrites(page, "PATCH", `/api/v1/issues/${parent}`);
  await openBoard(page, true);
  const cell = page
    .getByRole("region", { name: "No priority lane" })
    .getByRole("region", { name: "In progress", exact: true });
  const card = cell.getByRole("article", { name: `${parent} ${tree.parent.title}` });
  const p0Backlog = page
    .getByRole("region", { name: "P0 lane" })
    .getByRole("region", { name: "Backlog", exact: true });
  await dropIntoBacklogLeftOut(page, parent, card, p0Backlog);
  return { change, patches, tree };
}

/** The drop `boardDropLeftOut` leaves a row at, once its question has closed. */
interface BoardDropLeftOut<Watched> extends LoneCardAndTree {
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
  watch: (seed: LoneCardAndTree) => Promise<Watched>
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

/** The kinds of kept write (`KeptWrite.kind`) this branch has kept that no build of the page
 *  before it knows: the mark of the place a board drop gave up (`board-place`, board-place.ts),
 *  and `board-drop-change`, the kind of its own the branch kept a drop's chosen status change as
 *  until that change was a plain write again. Such a build knows the mark's presentation
 *  (`once-refused`, write-storage.ts's `PRESENTATIONS`) no better, and drops it for that as it loads;
 *  the rename stands for both, since either drops the mark alone. */
const KINDS_AN_OLDER_BUILD_DOES_NOT_KNOW: readonly string[] = ["board-place", "board-drop-change"];

/** What `reloadRewritingKeptWrites` changes in each write the tab keeps as the load begins: the
 *  kind of each write of one of `rename`'s kinds, to `to`; or the press of every write, moved
 *  `earlierBy` milliseconds earlier (`KeptWrite.pressedAt`). Plain data, since a script the page
 *  runs makes the change. */
type KeptWriteRewrite =
  | { readonly rename: readonly string[]; readonly to: string }
  | { readonly earlierBy: number };

/** Where the load `reloadRewritingKeptWrites` makes leaves, on the page's `window`, the names of
 *  the entries it changed. */
const REWRITTEN_ENTRIES = "__dispatchRewrittenKeptWrites";

/**
 * Reloads `page` with each write the tab keeps for a reload (`dispatch.write:<key>`,
 * write-storage.ts) changed as `rewrite` says before any script of the load runs, and every other
 * kept write left as it is: the load's write store then reads the tab so changed
 * (`Writes.resume`). The change runs as the load begins rather than in the page before it, so
 * nothing the page keeps as it goes writes a write back as it was. Answers the names of the
 * entries it changed.
 */
async function reloadRewritingKeptWrites(page: Page, rewrite: KeptWriteRewrite): Promise<string[]> {
  const rewriting = await page.addInitScript(
    ({ at, change }) => {
      const rewritten: string[] = [];
      for (const [name, json] of Object.entries(window.sessionStorage)) {
        if (!name.startsWith("dispatch.write:")) continue;
        let kept: unknown;
        try {
          kept = JSON.parse(json);
        } catch {
          continue;
        }
        if (typeof kept !== "object" || kept === null) continue;
        let changed: object | undefined;
        if ("rename" in change) {
          if (
            "kind" in kept &&
            typeof kept.kind === "string" &&
            change.rename.includes(kept.kind)
          ) {
            changed = { ...kept, kind: change.to };
          }
        } else if ("pressedAt" in kept && typeof kept.pressedAt === "number") {
          changed = { ...kept, pressedAt: kept.pressedAt - change.earlierBy };
        }
        if (changed === undefined) continue;
        window.sessionStorage.setItem(name, JSON.stringify(changed));
        rewritten.push(name);
      }
      Reflect.set(window, at, rewritten);
    },
    { at: REWRITTEN_ENTRIES, change: rewrite }
  );
  try {
    await page.reload();
  } finally {
    await rewriting.dispose();
  }
  return page.evaluate(
    (at): string[] => (Reflect.get(window, at) as string[] | undefined) ?? [],
    REWRITTEN_ENTRIES
  );
}

/**
 * Reloads `page` into a build of the page that does not know `KINDS_AN_OLDER_BUILD_DOES_NOT_KNOW`,
 * as a reload may land while a rollout or a rollback serves two builds: each kept write whose kind
 * is one of them is renamed to a kind no build knows as the load begins
 * (`reloadRewritingKeptWrites`), so the load's write store reads the tab as that build reads it,
 * and drops each renamed write unmade (`Writes.resume`). Fails the row where the load renamed
 * nothing, since a reload that met none of those kinds proves nothing of that build.
 */
export async function reloadIntoAnOlderBuild(page: Page): Promise<void> {
  const renamed = await reloadRewritingKeptWrites(page, {
    rename: KINDS_AN_OLDER_BUILD_DOES_NOT_KNOW,
    to: "a-kind-of-a-newer-build",
  });
  expect(
    renamed.length,
    "the reload met no kept write of a kind an older build does not know"
  ).toBeGreaterThan(0);
}

/**
 * Reloads `page` as if `ms` more had passed since each write the tab keeps for a reload was
 * pressed: the press of every kept write is moved `ms` earlier as the load begins
 * (`reloadRewritingKeptWrites`), which is all a reload reads a write's age from
 * (`KEPT_SEND_RESUME_MS`, write-storage.ts), while the page's clock, its timers and each key's
 * mint time stay as they are. Fails the row where the load moved none, since a reload that met no
 * kept write proves nothing of its age.
 */
export async function reloadAsIfPressedEarlier(page: Page, ms: number): Promise<void> {
  const aged = await reloadRewritingKeptWrites(page, { earlierBy: ms });
  expect(aged.length, "the reload met no kept write to move earlier").toBeGreaterThan(0);
}

/**
 * Makes every load of `page` from now on behave as a browser that fires no `beforeunload` as it
 * leaves the page, as WebKit on iOS may not: before any script of the load runs, an init script
 * adds the first `beforeunload` listener of `window`, which stops the event reaching every
 * listener the page adds after it (`stopImmediatePropagation`). Called before the page's first
 * load, so the page it leaves on a reload has that listener first too. What the page does as it
 * goes then rests on `pagehide` alone.
 */
export async function withoutBeforeUnload(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.addEventListener("beforeunload", (event) => event.stopImmediatePropagation(), true);
  });
}

/** The entry of a copied tab's `sessionStorage` that says `copyTab` has set the tab's first
 *  entries: a name no build of the page reads. */
const COPIED_TAB = "e2e.copied-tab";

/**
 * Copies the tab of `page` as a browser's Duplicate tab does: a new page of its context whose
 * `sessionStorage` starts as every entry `page`'s holds now, set before any script of the copy's
 * first load of the app runs (`addInitScript`), so that load takes up the writes `page` keeps
 * (`Writes.resume`) with no press of its own. A later load of the copy starts from what the copy
 * holds by then, as a reload of a copied tab does. The copy has loaded nothing yet: the row sets
 * its holds at the route and its watchers on it, then opens a page of the app there.
 */
export async function copyTab(page: Page): Promise<Page> {
  const entries = await page.evaluate((): [string, string][] =>
    Object.entries(window.sessionStorage)
  );
  const copy = await page.context().newPage();
  await copy.addInitScript(
    ({ copied, kept }) => {
      if (window.sessionStorage.getItem(copied) !== null) return;
      for (const [name, value] of kept) window.sessionStorage.setItem(name, value);
      window.sessionStorage.setItem(copied, "");
    },
    { copied: COPIED_TAB, kept: entries }
  );
  return copy;
}

/** A second tab of the same browser whose sign-out goes to a local server that takes
 *  `POST /auth/logout` and never answers, as `keyed-writes.e2e.ts` does: `start` presses Sign out
 *  there and confirms the discard, so the first tab holds its writes for the sign-out; `close`
 *  closes the tab without its sign-out reaching Dispatch, so the person stays signed in and the
 *  hold lifts; `cleanup` closes the tab if it is still open and tears down the local server. */
export interface SilentSignOutTab {
  readonly cleanup: () => Promise<void>;
  readonly close: () => Promise<void>;
  readonly start: () => Promise<void>;
}

/** Opens a second page of `context` on `/` whose `POST /auth/logout` is routed to a local server
 *  that accepts the connection and never answers: a route left unanswered is not enough, since
 *  Chromium sends a paused request on to Dispatch once its page closes. */
export async function openSilentSignOutTab(context: BrowserContext): Promise<SilentSignOutTab> {
  const held: Socket[] = [];
  const silent = createServer((socket) => held.push(socket));
  const listening = Promise.withResolvers<void>();
  silent.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  const { port } = silent.address() as AddressInfo;
  const tab = await context.newPage();
  const sent = Promise.withResolvers<void>();
  try {
    tab.on("dialog", (dialog) => void dialog.accept());
    await tab.route("**/auth/logout", async (route) => {
      sent.resolve();
      await route.continue({ url: `http://127.0.0.1:${port}/auth/logout` });
    });
    await tab.goto("/");
  } catch (error) {
    if (!tab.isClosed()) await tab.close();
    for (const socket of held) socket.destroy();
    silent.close();
    throw error;
  }
  const closeTab = async () => {
    if (!tab.isClosed()) await tab.close();
  };
  return {
    cleanup: async () => {
      await closeTab();
      for (const socket of held) socket.destroy();
      silent.close();
    },
    close: closeTab,
    start: async () => {
      await tab.bringToFront();
      await tab.getByRole("button", { name: "Sign out" }).click();
      await sent.promise;
    },
  };
}
