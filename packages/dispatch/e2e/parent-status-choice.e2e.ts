/** @stack real each question is the server's dry run of a status change, which the row holds
 *  against its own call of that dry run, and each choice is read back from the issues the server
 *  wrote */
import type { StatusChangeEntry, StatusChangeInput } from "../web/src/api/types";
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
import { listTrigger, pickFromList } from "./filters";
import { type KeyedWrite, watchWrites } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** What each choice's button says (`CHOICE_LABELS`, ParentStatusDialog.tsx), as a person reads
 *  it and clicks it. */
const choiceLabel: Readonly<Record<ParentStatusOption, string>> = {
  include_children: "Move them with it",
  unlink_children: "Unlink them",
};

/** An issue as Dispatch holds it: its status and its parent. */
interface Standing {
  readonly parent: string | null;
  readonly status: string;
}

/** A parent in progress with open issues two levels under it: a child in `todo` over a grandchild
 *  in `in_progress`, and a child in `backlog`. Answers the four issues and how each was seeded. */
async function seedTree(name: string) {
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
    patchIssue(parent.key, { status: "in_progress" }),
    patchIssue(working.key, { status: "todo" }),
    patchIssue(grandchild.key, { status: "in_progress" }),
    patchIssue(waiting.key, { status: "backlog" }),
  ]);
  const seeded: Record<string, Standing> = {
    [parent.key]: { parent: null, status: "in_progress" },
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

/** The question a close of `key` asks while an open issue below it would stop the close
 *  (`ParentStatusDialog`). */
function question(page: Page, key: string): Locator {
  return page.getByRole("dialog", { name: `Move ${key} to ${statusText("done")}?` });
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
 * Holds `dialog`, the question of `key`'s close, to what Dispatch says of that close now: it names
 * the open `children` as the issues that stop the close, each with its status; it offers `options`
 * and no other choice; and under each choice it lists what the test's own call of the API's dry
 * run of that option answers. Answers those dry runs' entries.
 */
async function expectQuestion(
  dialog: Locator,
  key: string,
  children: readonly string[],
  options: readonly ParentStatusOption[]
): Promise<Partial<Record<ParentStatusOption, readonly StatusChangeEntry[]>>> {
  const named = await Promise.all(
    children.map(async (child) => {
      const issue = await getIssue(child);
      return `${issue.key} ${issue.title} (child, ${statusText(issue.status)})`;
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
    const input: StatusChangeInput = { dry_run: true, status: "done" };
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

// R24 (k40), as the parent-status rule now reads it: only a close can break Dispatch's rule, a
// closed issue having no open issue below it, so a close over an open child asks first, on the
// issue page and on the board, and every other status write goes unasked. On the issues table, a
// move under an open epic goes unasked, and a move under a done epic asks to reopen it first,
// listing each closed issue above the epic that the reopen moves too. Here that is none: the e2e
// server lists no project in DISPATCH_PARENT_STATUS_RULE_PROJECTS (run-server.sh), and a reopen
// moves only the closed issues of a listed project, so the closed issue above the epic stays done
// and the question names the epic alone. Listing none is also the case D8 makes the page ask in:
// the dry run judges a close as the rule would whatever the setting, so every close below would
// land unasked if the page did not ask.
// SLOW(>=2s): nineteen seeded issues, two issue pages, the board with two whole-card drags and the
// issues table, and six questions, each with the page's dry runs and the row's own.
test("parent-status-choice: a parent's close asks which way its open issues go, and nothing else asks", async ({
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
  const stray = await createIssue({ project: "CORE", title: "Work for an epic that closes" });
  const closing = await createIssue({
    labels: ["epic"],
    project: "CORE",
    title: "Epic that closes once it is picked",
  });
  const roadmap = await createIssue({ project: "CORE", title: "Roadmap the epic moves under" });
  await Promise.all([
    patchIssue(shelved.key, { status: "backlog" }),
    patchIssue(child.key, { status: "backlog" }),
    patchIssue(loose.key, { status: "in_progress" }),
    patchIssue(epic.key, { status: "backlog" }),
    patchIssue(stray.key, { status: "todo" }),
    patchIssue(closing.key, { status: "backlog" }),
    patchIssue(roadmap.key, { status: "in_progress" }),
  ]);
  const seeded = await standing();
  // The seed is what each step below is about, read back from Dispatch.
  expect(seeded).toEqual({
    ...first.seeded,
    ...second.seeded,
    ...third.seeded,
    [shelved.key]: { parent: null, status: "backlog" },
    [child.key]: { parent: shelved.key, status: "backlog" },
    [loose.key]: { parent: null, status: "in_progress" },
    [epic.key]: { parent: null, status: "backlog" },
    [stray.key]: { parent: null, status: "todo" },
    [closing.key]: { parent: null, status: "backlog" },
    [roadmap.key]: { parent: null, status: "in_progress" },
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
    const openChildren = [first.working.key, first.waiting.key];
    await closeButton.click();
    const p1Closing = question(page, p1);
    const choices = await expectQuestion(p1Closing, p1, openChildren, [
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
    await p1Closing.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(p1Closing).toBeHidden();
    expect(madeChanges(p1Posts)).toEqual([]);
    expect(p1Patches).toEqual([]);
    expect(await standing()).toEqual(seeded);

    // Nor does Keep as it is.
    await closeButton.click();
    await expect(p1Closing.getByRole("list", { name: "Choices" }).getByRole("button")).toHaveText([
      choiceLabel.include_children,
      choiceLabel.unlink_children,
    ]);
    await p1Closing.getByRole("button", { name: "Keep as it is", exact: true }).click();
    await expect(p1Closing).toBeHidden();
    expect(madeChanges(p1Posts)).toEqual([]);
    expect(p1Patches).toEqual([]);
    expect(await standing()).toEqual(seeded);

    // To the backlog, over children in To do and In progress, P1 goes at once: no dry run and no
    // question, and each child keeps its status.
    const p1Checked = p1Posts.length;
    await pickFromList(statusPick, statusText("backlog"));
    await expect
      .poll(() => standing(Object.keys(first.seeded)))
      .toEqual({ ...first.seeded, [p1]: { parent: null, status: "backlog" } });
    expect(p1Posts.slice(p1Checked)).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    // Then to done, Unlink them leaves P1's open children roots and P1 done.
    await expect(statusPick).toHaveAttribute("data-issue-status", "backlog");
    await closeButton.click();
    await expectQuestion(p1Closing, p1, openChildren, ["include_children", "unlink_children"]);
    await p1Closing.getByRole("button", { name: choiceLabel.unlink_children }).click();
    await expect(p1Closing).toBeHidden();
    await expect
      .poll(() => standing(Object.keys(first.seeded)))
      .toEqual({
        [p1]: { parent: null, status: "done" },
        [first.working.key]: { parent: null, status: "todo" },
        [first.grandchild.key]: { parent: first.working.key, status: "in_progress" },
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
    const p2Closing = question(page, p2);
    await expectQuestion(
      p2Closing,
      p2,
      [second.working.key, second.waiting.key],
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

    // P3's card dragged to Backlog goes at once: no dry run and no question, and each of P3's
    // open issues keeps its status and its parent.
    const p3 = third.parent.key;
    const p3Posts = watchWrites(page, "POST", `/api/v1/issues/${p3}/status-change`, isStatusChange);
    await mouseDrag(
      page,
      inProgress.getByRole("article", { name: `${p3} ${third.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await expect
      .poll(() => standing(Object.keys(third.seeded)))
      .toEqual({ ...third.seeded, [p3]: { parent: null, status: "backlog" } });
    expect(p3Posts).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    // The issue page of `child`: `child` to In progress under `shelved`, on the backlog, goes at
    // once, and `shelved` stays on the backlog.
    const childPosts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${child.key}/status-change`,
      isStatusChange
    );
    await page.goto(`/issues/${child.key}`);
    await expect(page.getByRole("heading", { level: 1, name: child.title })).toBeVisible();
    await pickFromList(statusPick, statusText("in_progress"));
    await expect
      .poll(() => standing([shelved.key, child.key]))
      .toEqual({
        [shelved.key]: { parent: null, status: "backlog" },
        [child.key]: { parent: shelved.key, status: "in_progress" },
      });
    expect(childPosts).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    // The project's issues table: Move to epic of `loose`, in progress, to `epic`, on the backlog,
    // goes at once: an open epic takes an open issue at any status.
    const epicPosts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${epic.key}/status-change`,
      isStatusChange
    );
    await page.goto("/projects/CORE/issues");
    // The board above left Board as alice's view of the project; the issues table is its List.
    await page.getByRole("button", { name: "List", exact: true }).click();
    // The selection bar's Move to epic is the shared single pick, which names each epic by its
    // title (INFRA-3135's R3).
    const epicPick = listTrigger(page, "Move to epic");
    const moveButton = page.getByRole("button", { name: "Move", exact: true });
    await page.getByRole("checkbox", { name: `Select ${loose.key}`, exact: true }).check();
    await pickFromList(epicPick, epic.title);
    await moveButton.click();
    await expect
      .poll(() => standing([loose.key, epic.key]))
      .toEqual({
        [loose.key]: { parent: epic.key, status: "in_progress" },
        [epic.key]: { parent: null, status: "backlog" },
      });
    expect(epicPosts).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    // Move to epic of `stray` to `closing`, which moves under `roadmap` once it is picked, and
    // closes, and `roadmap` with it: the table asks to reopen `closing` first, and lists that
    // change as the dry run of the reopen answers it.
    const closingPosts = watchWrites(
      page,
      "POST",
      `/api/v1/issues/${closing.key}/status-change`,
      isStatusChange
    );
    const strayPatches = watchWrites(page, "PATCH", `/api/v1/issues/${stray.key}`);
    const straySelect = page.getByRole("checkbox", { name: `Select ${stray.key}`, exact: true });
    await straySelect.check();
    await pickFromList(epicPick, closing.title);
    // A closed issue takes no new parent, so `closing` moves before it closes.
    await patchIssue(closing.key, { parent: roadmap.key });
    await patchIssue(closing.key, { status: "done" });
    await patchIssue(roadmap.key, { status: "done" });
    // The live update of the close reaches the table, whose list of epics offers it no more.
    await epicPick.click();
    await expect(page.getByRole("option", { name: closing.title })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await moveButton.click();
    const reopening = page.getByRole("dialog", { name: `Reopen ${closing.key} too?` });
    const reopenChanges = reopening.getByRole("list", { name: "Changes" }).getByRole("listitem");
    const dryRun = await changeIssueStatus(closing.key, { dry_run: true, status: "in_progress" });
    const changed = dryRun.changed ?? [];
    // CORE is no listed project, so the reopen moves no issue above `closing`: `roadmap` is in
    // no entry.
    expect(changed.map(entryLine)).toEqual([
      entryLine({ key: closing.key, parent: roadmap.key, status: "in_progress" }),
    ]);
    // The one change is the epic's own, so its line names the epic's title, which the seed holds.
    const changeLines = [`${closing.key} “${closing.title}” moves to ${statusText("in_progress")}`];
    await expect(reopenChanges).toHaveText(changeLines);
    expect(madeChanges(closingPosts)).toEqual([]);
    expect(strayPatches).toEqual([]);

    // Confirmed: the reopen is a plain status change to In progress, and `closing` is in progress
    // with `stray` under it, and `roadmap` still done above it. A Cancel leaves no epic staged,
    // and the closed epic cannot be picked again, so the unit rows of `IssuesTable.test.tsx` hold
    // that a Cancel writes nothing.
    await reopening.getByRole("button", { name: "Reopen it too", exact: true }).click();
    await expect(reopening).toBeHidden();
    await expect
      .poll(() => standing([stray.key, closing.key, roadmap.key]))
      .toEqual({
        [stray.key]: { parent: closing.key, status: "todo" },
        [closing.key]: { parent: roadmap.key, status: "in_progress" },
        [roadmap.key]: { parent: null, status: "done" },
      });
    expect(madeChanges(closingPosts)).toEqual([{ status: "in_progress" }]);
  } finally {
    await context.close();
  }
});
