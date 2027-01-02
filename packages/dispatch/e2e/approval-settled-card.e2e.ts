/** @stack real an approval answered in the Inbox keeps its question where the open card drew it:
 *  the same top, height and line breaks, read again in Done; an approval of one document settles
 *  to its headline, its version link, its instruction and the choice not taken; an answered card
 *  says its decision once and leaves room above Referenced by */
import {
  answerAsk,
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askControls, inboxRow, selectRow } from "./inbox-pane";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const session = {
  actor: { id: "e2e-settled-card", kind: "session" as const, origin: { session_title: "planner" } },
  as: "agent" as const,
};

const SUMMARY = "The live sync replaces the nightly export, so the ledger keeps one clock.";

interface Placed {
  readonly asker: { readonly left: number; readonly top: number };
  readonly question: { readonly height: number; readonly left: number; readonly top: number };
  readonly lines: readonly { readonly text: string; readonly width: number }[];
}

async function placed(card: Locator): Promise<Placed> {
  return await card.evaluate((root) => {
    const frame = root.getBoundingClientRect();
    const textNode = (test: (words: string) => boolean): Text | null => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      while (walker.nextNode()) {
        const node = walker.currentNode as Text;
        if (test(node.data)) return node;
      }
      return null;
    };
    const asker = textNode((words) => words.trim() === "planner")?.parentElement;
    const start = textNode((words) => /^\s*Approve\b/.test(words));
    const block = start?.parentElement?.closest("p") ?? start?.parentElement?.closest("div");
    if (asker == null || block == null) throw new Error("the card draws no asker or question");
    const box = block.getBoundingClientRect();
    const rows = new Map<number, { left: number; right: number; text: string }>();
    const texts = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    while (texts.nextNode()) {
      const node = texts.currentNode as Text;
      for (let at = 0; at < node.data.length; at += 1) {
        range.setStart(node, at);
        range.setEnd(node, at + 1);
        const rect = range.getClientRects()[0];
        if (rect === undefined) continue;
        const key = Math.round(rect.top - box.top);
        const row = rows.get(key) ?? { left: rect.left, right: rect.right, text: "" };
        row.left = Math.min(row.left, rect.left);
        row.right = Math.max(row.right, rect.right);
        row.text += node.data[at];
        rows.set(key, row);
      }
    }
    const round = (value: number) => Math.round(value * 2) / 2;
    const at = asker.getBoundingClientRect();
    return {
      asker: { left: round(at.left - frame.left), top: round(at.top - frame.top) },
      lines: [...rows.entries()]
        .sort(([one], [two]) => one - two)
        .map(([, row]) => ({ text: row.text.trim(), width: round(row.right - row.left) })),
      question: {
        height: round(box.height),
        left: round(box.left - frame.left),
        top: round(box.top - frame.top),
      },
    };
  });
}

for (const [width, key] of [
  [1440, "STLW"],
  [390, "STLN"],
] as const) {
  test(`at ${width} px the question and the asker stand still when Approve settles the card`, async ({
    browser,
  }) => {
    await createProject({ key, name: "Mirror rollout" });
    const issue = await createIssue({
      project: key,
      spec: "The retry budget is three.",
      title: "Mirror rollout",
    });
    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ find: "three", op: "replace", with: "seven" }], summary: "A longer budget" },
      session
    );
    await createIssueArtifact(issue.key, {
      content: "# Checks\n\nThe mirror answers.\n",
      name: "verification.md",
    });
    const { ask } = withOpenedAsk(
      await requestApproval(
        issue.primary_artifact_id,
        { include_verification: true, summary: SUMMARY },
        session
      )
    );
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(`/?item=${ask.id}&assignee=everyone`);
      const card = await askControls(page, ask.id);
      await expect(card).toBeVisible();
      const before = await placed(card);
      expect(before.lines.length, "the question wraps, so its breaks are read").toBeGreaterThan(1);
      await card.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(inboxRow(page, ask.id)).toHaveCount(0);
      await page.goto("/?show=done&assignee=everyone");
      await selectRow(page, ask.id);
      const settled = page
        .locator("article[data-ask-card]")
        .filter({ has: page.locator(`[data-ask-record="${ask.id}"]`) })
        .first();
      await expect(settled).toBeVisible();
      expect(await placed(settled)).toEqual(before);
    } finally {
      await alice.close();
    }
  });
}

for (const [width, key] of [
  [1440, "STOW"],
  [390, "STON"],
] as const) {
  test(`at ${width} px an approval of one document settles to its headline, its version, its instruction and the choice not taken`, async ({
    browser,
  }) => {
    await createProject({ key, name: "Mirror rollout" });
    const issue = await createIssue({
      project: key,
      spec: "The retry budget is three.",
      title: "Mirror rollout",
    });
    await editArtifact(
      issue.primary_artifact_id,
      { ops: [{ find: "three", op: "replace", with: "seven" }], summary: "A longer budget" },
      session
    );
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: SUMMARY }, session)
    );
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
      await page.goto(`/?item=${ask.id}&assignee=everyone`);
      const card = await askControls(page, ask.id);
      await card.getByRole("button", { exact: true, name: "Approve" }).click();
      await expect(inboxRow(page, ask.id)).toHaveCount(0);
      await page.goto("/?show=done&assignee=everyone");
      await selectRow(page, ask.id);
      const settled = page
        .locator("article[data-ask-card]")
        .filter({ has: page.locator(`[data-ask-record="${ask.id}"]`) })
        .first();
      const result = settled.locator('[data-ask-result="approved"]');
      const headline = result.locator("[data-ask-result-headline]");
      await expect(headline).toHaveText("You approved");
      const link = result.getByRole("link", { name: /^spec\.md\sv2$/ });
      await expect(link).toHaveCount(1);
      await expect(link).toHaveAttribute("href", /[?&]v=2(&|$)/);
      const said = await headline.boundingBox();
      const version = await link.boundingBox();
      if (said === null || version === null) throw new Error("the band draws no headline or link");
      if (width === 1440) {
        expect(Math.abs(version.y - said.y), "the version stands beside the headline").toBeLessThan(
          4
        );
      } else {
        expect(version.y, "the version stands under the headline").toBeGreaterThanOrEqual(
          said.y + said.height - 1
        );
      }
      const instruction = result.locator(
        "[data-ask-result-headline] ~ [data-ask-option-description]"
      );
      await expect(instruction).toHaveText("Approve this version of the document.");
      await expect(instruction).toBeVisible();
      const others = settled.getByRole("list", { name: "Not chosen" }).getByRole("listitem");
      await expect(others).toHaveCount(1);
      await expect(others.locator("[data-ask-option-label]")).toHaveText(["Request changes"]);
      await expect(others.locator("[data-ask-option-description]")).toHaveText([
        "Say what must change before it can be approved.",
      ]);
      await expect(others.locator("[data-ask-option-description]")).toBeVisible();
      await expect(settled.getByRole("list", { name: "Options" })).toHaveCount(0);
      await expect(settled.getByRole("img", { name: "Selected" })).toHaveCount(0);
      await expect(settled.locator("[data-ask-card-head] [data-ask-state]")).toHaveCount(0);
      await expect(settled.locator("[data-ask-card-head]")).not.toContainText("Approved");
      await expect(settled.getByRole("button", { name: /other option/i })).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
}

async function answeredQuestion(key: string): Promise<{ id: string; issue: string }> {
  await createProject({ key, name: "Mirror rollout" });
  const issue = await createIssue({ project: key, title: "Mirror rollout" });
  const ask = await createAsk(
    issue.key,
    {
      options: [
        { description: "The ledger moves first and the mirror follows.", label: "Ledger first" },
        { description: "The ledger follows a day later.", label: "Mirror first" },
      ],
      question: "Which service moves first?",
    },
    session
  );
  await answerAsk(
    ask.id,
    { expected_edited_at: null, selected: ["Mirror first"] },
    { login: "alice" }
  );
  return { id: ask.id, issue: issue.key };
}

async function openSettled(page: Page, width: number, id: string): Promise<Locator> {
  await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
  await page.goto("/?show=done&assignee=everyone");
  await selectRow(page, id);
  const settled = page
    .locator("article[data-ask-card]")
    .filter({ has: page.locator(`[data-ask-record="${id}"]`) })
    .first();
  await expect(settled.locator("[data-ask-result-headline]")).toHaveText("You chose Mirror first");
  return settled;
}

for (const [width, key] of [
  [1440, "STDW"],
  [390, "STDN"],
] as const) {
  test(`at ${width} px an answered card says its decision once: its chosen label stands once, title bar included`, async ({
    browser,
  }) => {
    const { id } = await answeredQuestion(key);
    const alice = await asUser(browser, "alice");
    try {
      const settled = await openSettled(await alice.newPage(), width, id);
      const words = await settled.innerText();
      expect(words.split("Mirror first").length - 1, "the chosen label in the card").toBe(1);
      await expect(settled.locator("[data-ask-card-head]")).not.toContainText("Answered");
      await expect(settled.locator("[data-ask-card-head] [data-ask-state]")).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
}

for (const [width, key] of [
  [1440, "STRW"],
  [390, "STRN"],
] as const) {
  test(`at ${width} px an answered card leaves at least 24 px above Referenced by, and Not chosen stands in line with the headline's words`, async ({
    browser,
  }) => {
    const { id, issue } = await answeredQuestion(key);
    await createIssue({
      project: key,
      spec: `The rollout follows dispatch://${issue}/ask/${id} before the move.`,
      title: "Rollout notes",
    });
    const alice = await asUser(browser, "alice");
    try {
      const settled = await openSettled(await alice.newPage(), width, id);
      const toggle = settled.getByRole("button", { name: /^Referenced by/ });
      await expect(toggle).toBeVisible({ timeout: 30_000 });
      const gap = await toggle.evaluate((node) => {
        let at: Element | null = node;
        while (at !== null && at.previousElementSibling === null) at = at.parentElement;
        const above = at?.previousElementSibling;
        if (above == null) throw new Error("nothing stands above Referenced by");
        return node.getBoundingClientRect().top - above.getBoundingClientRect().bottom;
      });
      expect(gap, "the room above Referenced by").toBeGreaterThanOrEqual(24);
      const left = (part: Locator) => part.evaluate((node) => node.getBoundingClientRect().left);
      const words = await left(settled.locator("[data-ask-result-headline]"));
      const notChosen = settled.getByText("Not chosen", { exact: true });
      expect(
        Math.abs((await left(notChosen)) - words),
        "Not chosen under the headline"
      ).toBeLessThan(0.5);
      const label = settled
        .getByRole("list", { name: "Not chosen" })
        .locator("[data-ask-option-label]");
      expect(
        Math.abs((await left(label)) - words),
        "a label not chosen under the headline"
      ).toBeLessThan(0.5);
    } finally {
      await alice.close();
    }
  });
}
