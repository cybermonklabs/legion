/** @stack real each question is the server's dry run of a status change, which the row holds
 *  against its own call of that dry run, and each choice is read back from the issues the server
 *  wrote */
import type { StatusChangeEntry } from "../web/src/api/types";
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

const choiceLabel: Readonly<Record<ParentStatusOption, string>> = {
  include_children: "Move them with it",
  unlink_children: "Unlink them",
};

interface Standing {
  readonly parent: string | null;
  readonly status: string;
}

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

async function standing(keys?: readonly string[]): Promise<Record<string, Standing>> {
  const issues = await listIssues("CORE");
  return Object.fromEntries(
    issues
      .filter((issue) => keys === undefined || keys.includes(issue.key))
      .map((issue) => [issue.key, { parent: issue.parent, status: issue.status }])
  );
}

type IssueWrite = Readonly<Record<string, unknown>>;

function isIssueWrite(body: unknown): body is IssueWrite {
  return typeof body === "object" && body !== null;
}

function watchIssueWrites(page: Page, key: string): KeyedWrite<IssueWrite>[] {
  return watchWrites(page, "PATCH", `/api/v2/issues/${key}`, isIssueWrite);
}

function statusChanges(writes: readonly KeyedWrite<IssueWrite>[]): IssueWrite[] {
  return writes
    .map(({ input }) => input)
    .filter((input) =>
      ["dry_run", "include_children", "unlink_children"].some((option) => input[option] === true)
    );
}

function madeWrites(writes: readonly KeyedWrite<IssueWrite>[]): IssueWrite[] {
  return writes.map(({ input }) => input).filter((input) => input.dry_run !== true);
}

function question(page: Page, key: string): Locator {
  return page.getByRole("dialog", { name: `Move ${key} to ${statusText("done")}?` });
}

function entryLine(entry: Pick<StatusChangeEntry, "key" | "parent" | "status">): string {
  const parent = entry.parent === null ? "no parent" : `under ${entry.parent}`;
  return `${entry.key}: ${statusText(entry.status)}, ${parent}`;
}

function sorted(lines: readonly string[]): string[] {
  return [...lines].sort();
}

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
    const changed =
      (await changeIssueStatus(key, { dry_run: true, [option]: true, status: "done" })).changed ??
      [];
    await expect(
      dialog
        .getByRole("list", { name: `What ${choiceLabel[option]} changes` })
        .getByRole("listitem")
    ).toHaveText(changed.map(entryLine));
    answers[option] = changed;
  }
  return answers;
}

// SLOW(>=2s): nineteen seeded issues, two issue pages, the board with two whole-card drags and the
test("parent-status-choice: a parent's close asks which way its open issues go, and nothing else asks", async ({
  browser,
}) => {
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

    const p1 = first.parent.key;
    const p1Writes = watchIssueWrites(page, p1);
    await page.goto(`/issues/${p1}`);
    await expect(page.getByRole("heading", { level: 1, name: first.parent.title })).toBeVisible();
    const closeButton = page.getByRole("button", { name: "Close issue", exact: true });
    const statusPick = page.locator("[data-issue-status]");
    const openChildren = [first.working.key, first.waiting.key];
    await closeButton.click();
    const p1Closing = question(page, p1);
    const choices = await expectQuestion(p1Closing, p1, openChildren, [
      "include_children",
      "unlink_children",
    ]);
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

    await p1Closing.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(p1Closing).toBeHidden();
    expect(madeWrites(p1Writes)).toEqual([]);
    expect(await standing()).toEqual(seeded);

    await closeButton.click();
    await expect(p1Closing.getByRole("list", { name: "Choices" }).getByRole("button")).toHaveText([
      choiceLabel.include_children,
      choiceLabel.unlink_children,
    ]);
    await p1Closing.getByRole("button", { name: "Keep as it is", exact: true }).click();
    await expect(p1Closing).toBeHidden();
    expect(madeWrites(p1Writes)).toEqual([]);
    expect(await standing()).toEqual(seeded);

    const p1Checked = p1Writes.length;
    await pickFromList(statusPick, statusText("backlog"));
    await expect
      .poll(() => standing(Object.keys(first.seeded)))
      .toEqual({ ...first.seeded, [p1]: { parent: null, status: "backlog" } });
    expect(statusChanges(p1Writes.slice(p1Checked))).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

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

    const p3 = third.parent.key;
    const p3Writes = watchIssueWrites(page, p3);
    await mouseDrag(
      page,
      inProgress.getByRole("article", { name: `${p3} ${third.parent.title}` }),
      page.getByRole("region", { name: "Backlog", exact: true })
    );
    await expect
      .poll(() => standing(Object.keys(third.seeded)))
      .toEqual({ ...third.seeded, [p3]: { parent: null, status: "backlog" } });
    expect(statusChanges(p3Writes)).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    const childWrites = watchIssueWrites(page, child.key);
    await page.goto(`/issues/${child.key}`);
    await expect(page.getByRole("heading", { level: 1, name: child.title })).toBeVisible();
    await pickFromList(statusPick, statusText("in_progress"));
    await expect
      .poll(() => standing([shelved.key, child.key]))
      .toEqual({
        [shelved.key]: { parent: null, status: "backlog" },
        [child.key]: { parent: shelved.key, status: "in_progress" },
      });
    expect(statusChanges(childWrites)).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    const epicWrites = watchIssueWrites(page, epic.key);
    await page.goto("/projects/CORE/issues");
    await page.getByRole("button", { name: "List", exact: true }).click();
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
    expect(statusChanges(epicWrites)).toEqual([]);
    await expect(page.getByRole("dialog")).toHaveCount(0);

    const closingWrites = watchIssueWrites(page, closing.key);
    const strayWrites = watchIssueWrites(page, stray.key);
    const straySelect = page.getByRole("checkbox", { name: `Select ${stray.key}`, exact: true });
    await straySelect.check();
    await pickFromList(epicPick, closing.title);
    await patchIssue(closing.key, { parent: roadmap.key });
    const closingRow = page.getByRole("checkbox", { name: `Select ${closing.key}`, exact: true });
    await expect(closingRow, "the page has the epic's new parent").toBeVisible();
    await patchIssue(closing.key, { status: "done" });
    await patchIssue(roadmap.key, { status: "done" });
    await expect(closingRow, "the page has the epic's close").toHaveCount(0);
    await epicPick.click();
    await expect(page.getByRole("option", { name: closing.title })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await moveButton.click();
    const reopening = page.getByRole("dialog", { name: `Reopen ${closing.key} too?` });
    const reopenChanges = reopening.getByRole("list", { name: "Changes" }).getByRole("listitem");
    const dryRun = await changeIssueStatus(closing.key, { dry_run: true, status: "in_progress" });
    const changed = dryRun.changed ?? [];
    expect(changed.map(entryLine)).toEqual([
      entryLine({ key: closing.key, parent: roadmap.key, status: "in_progress" }),
    ]);
    const changeLines = [`${closing.key} “${closing.title}” moves to ${statusText("in_progress")}`];
    await expect(reopenChanges).toHaveText(changeLines);
    expect(madeWrites(closingWrites)).toEqual([]);
    expect(strayWrites).toEqual([]);

    await reopening.getByRole("button", { name: "Reopen it too", exact: true }).click();
    await expect(reopening).toBeHidden();
    await expect
      .poll(() => standing([stray.key, closing.key, roadmap.key]))
      .toEqual({
        [stray.key]: { parent: closing.key, status: "todo" },
        [closing.key]: { parent: roadmap.key, status: "in_progress" },
        [roadmap.key]: { parent: null, status: "done" },
      });
    expect(madeWrites(closingWrites)).toEqual([{ status: "in_progress" }]);
  } finally {
    await context.close();
  }
});
