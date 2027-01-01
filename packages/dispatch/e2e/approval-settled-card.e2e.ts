/** @stack real an approval answered in the Inbox keeps its question where the open card drew it:
 *  the same top, height and line breaks, read again in Done; an approval of one document settles
 *  to its headline, its version link and both choices with their instructions */
import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { askControls, inboxRow, selectRow } from "./inbox-pane";
import { expect, type Locator, test } from "./test";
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
  test(`at ${width} px an approval of one document settles to its headline, its version and both choices`, async ({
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
      const options = settled.getByRole("list", { name: "Options" }).getByRole("listitem");
      await expect(options).toHaveCount(2);
      await expect(options.locator("[data-ask-option-label]")).toHaveText([
        "Approve",
        "Request changes",
      ]);
      await expect(options.locator("[data-ask-option-description]")).toHaveText([
        "Approve this version of the document.",
        "Say what must change before it can be approved.",
      ]);
      for (const description of await options.locator("[data-ask-option-description]").all()) {
        await expect(description).toBeVisible();
      }
      await expect(options.nth(0).getByRole("img", { name: "Selected" })).toHaveCount(1);
      await expect(options.nth(1).getByRole("img", { name: "Selected" })).toHaveCount(0);
      await expect(settled.getByRole("button", { name: /other option/i })).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
}
