/** @stack real A split request on the real server's planner, with stand-ins for its two models: its
 *  plan drawn on the parent's issue list and Children tab, and in the plan card from the Inbox. */
import { createIssue, createProject, getIssue, listIssues } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  bar,
  box,
  closeBar,
  hintOf,
  needsStandIns,
  openBar,
  planRow,
  runStart,
  TITLES_ASKED,
  titlesReply,
  untick,
} from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

const DOME = "Raise the dome";
const MIRROR = "Grind the mirror";
const MIRROR_EDITED = "Grind the main mirror";

interface Split {
  readonly kept: string;
  readonly moved: string;
  readonly parent: string;
}

async function seedSplit(): Promise<Split> {
  await createProject({ key: "CORE", name: "Core" });
  const parent = (await createIssue({ project: "CORE", title: "Observatory build" })).key;
  const kept = (await createIssue({ parent, project: "CORE", title: "Pour the pier" })).key;
  const moved = (await createIssue({ parent, project: "CORE", title: "Fit the dome shutter" })).key;
  await setDecisions({
    picks: {
      "assignee:$0": "nobody",
      "assignee:$1": "nobody",
      "parent:$0": parent,
      "parent:$1": parent,
      [`parent:${moved}`]: "$0",
      [`priority:${kept}`]: "1",
      "project:$0": "CORE",
      "project:$1": "CORE",
    },
    yes: ["op:create", "op:parent", "op:priority", "children", "moves", kept, moved],
  });
  await setModelRules([{ contains: TITLES_ASKED, reply: { text: titlesReply(DOME, MIRROR) } }]);
  return { kept, moved, parent };
}

function splitWords({ kept, moved, parent }: Split): string {
  return `split ${parent} in two: put ${moved} under a new issue for the dome, file another for the mirror, and set ${kept} to P1`;
}

function drawnAt(page: Page, key: string): Locator {
  return page.locator(`[data-issue-row="${key}"] [data-testid="going-planned"]`);
}

async function startSplit(page: Page, words: string): Promise<Locator> {
  await openBar(page);
  await box(page).fill(words);
  await expect(bar(page).getByRole("option").first(), "the Do row for the split").toHaveId(
    "search-option-do"
  );
  const started = runStart(page);
  await page.keyboard.press("Enter");
  expect(await started, "the run the bar started for the split").toEqual(expect.any(String));
  const plan = bar(page).getByRole("region", { name: "Plan" });
  await expect(plan.getByRole("checkbox"), "a tick for each row of the split").toHaveCount(4);
  return plan;
}

async function newIssueRow(plan: Locator, title: string): Promise<Locator> {
  const rows = plan.locator("[data-plan-row]");
  const count = await rows.count();
  for (let at = 0; at < count; at += 1) {
    const titleBox = rows.nth(at).getByRole("textbox");
    if ((await titleBox.count()) === 1 && (await titleBox.inputValue()) === title) {
      return rows.nth(at);
    }
  }
  throw new Error(`no row of the plan files a new issue titled “${title}”`);
}

test("on the parent's issue list the split's plan is drawn at the list: the new issues, the move and the new value", async ({
  page,
}) => {
  needsStandIns();
  const split = await seedSplit();
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Fit the dome shutter/u })).toBeVisible();

  await startSplit(page, splitWords(split));
  await closeBar(page);
  const under = drawnAt(page, split.parent);
  await expect(
    under.getByTestId("going-planned-new"),
    "the new issues drawn under the parent's row"
  ).toHaveCount(2);
  await expect(under, "the new issue for the dome").toContainText(DOME);
  await expect(under, "the new issue for the mirror").toContainText(MIRROR);
  await expect(drawnAt(page, split.moved), "the move drawn at the moved issue").toContainText(DOME);
  await expect(drawnAt(page, split.kept), "the new value drawn at the kept issue").toContainText(
    "P1"
  );
  await expect(page.getByTestId("going-page-bar-drawn"), "what the page says it drew").toHaveText(
    /^All 4 drawn on the page/u
  );
});

test("on the parent's page the split's plan is drawn on its Children tab", async ({ page }) => {
  needsStandIns();
  const split = await seedSplit();
  await page.goto(`/issues/${split.parent}`);
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Observatory build");
  await page.getByRole("tab", { name: /Children/u }).click();
  await expect(page.getByRole("link", { name: /Fit the dome shutter/u }).first()).toBeVisible();

  await startSplit(page, splitWords(split));
  await closeBar(page);
  const fresh = page.getByTestId("going-planned-new");
  await expect(fresh, "the new issues drawn on the Children tab").toHaveCount(2);
  await expect(fresh.filter({ hasText: DOME }), "the new issue for the dome").toHaveCount(1);
  await expect(fresh.filter({ hasText: MIRROR }), "the new issue for the mirror").toHaveCount(1);
  const changes = page.getByTestId("going-planned");
  await expect(
    changes.filter({ hasText: "P1" }),
    "the new value drawn at the kept child"
  ).toHaveCount(1);
  await expect(changes.filter({ hasText: DOME }), "the move drawn at the moved child").toHaveCount(
    1
  );
});

test("from the Inbox the split's plan is in the plan card: an untick takes the row that needs it, an edited title holds, and Enter runs exactly the rest", async ({
  page,
}) => {
  needsStandIns();
  const split = await seedSplit();
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();

  const plan = await startSplit(page, splitWords(split));
  await expect(page.getByTestId("going-planned"), "rows drawn on the Inbox").toHaveCount(0);
  await untick(plan, (await newIssueRow(plan, DOME)).getByRole("checkbox"));
  await expect(
    planRow(plan, split.moved).getByRole("checkbox"),
    "the move, which needs the unticked new issue"
  ).not.toBeChecked();
  await (await newIssueRow(plan, MIRROR)).getByRole("textbox").fill(MIRROR_EDITED);
  await expect(
    plan.getByRole("button", { name: "Approve 2 changes" }),
    "Approve once the plan can be read"
  ).toBeEnabled();
  await box(page).focus();
  const hint = hintOf(page);
  await expect(hint, "the hint once the plan can be read").toHaveText(
    /^Enter to (approve|see the plan|see the rest of the plan)$/u
  );
  if ((await hint.filter({ hasText: /to approve$/u }).count()) === 0) {
    await page.keyboard.press("Enter");
    await expect(hint, "the hint once every row was in view").toHaveText("Enter to approve");
  }
  await page.keyboard.press("Enter");
  const foot = bar(page).getByTestId("plan-run").locator("[data-plan-foot]");
  await expect(foot, "the foot once the plan landed").toContainText("Made");

  const issues = await listIssues("CORE");
  expect(
    issues.map((issue) => issue.title).sort(),
    "the issues of the project after the approval"
  ).toEqual(["Fit the dome shutter", MIRROR_EDITED, "Observatory build", "Pour the pier"].sort());
  expect(
    issues.find((issue) => issue.title === MIRROR_EDITED)?.parent,
    "the parent of the new issue"
  ).toBe(split.parent);
  expect((await getIssue(split.moved)).parent, "the parent of the unmoved issue").toBe(
    split.parent
  );
  expect((await getIssue(split.kept)).priority, "the priority of the kept issue").toBe(1);
  await expect(foot, "the foot names the changes made").toContainText("Made 2 changes");
});
