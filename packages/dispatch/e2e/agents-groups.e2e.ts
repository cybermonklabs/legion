/** @stack real counts one row of issue-page-m.e2e.ts, never committed */
import { expect, test } from "@playwright/test";
import { createAsk, createIssue, createProject } from "./api";
import { wordsUnder } from "./design-audits";
import { gotoIssue, openDetails } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { focusedNodeFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { asUser } from "./users";

const factsAsker = {
  actor: {
    id: "e2e-facts-asker",
    kind: "session" as const,
    origin: { session_title: "Facts asker (e2e)", tmux: "facts:2.1" },
  },
  as: "agent" as const,
};

for (let turn = 1; turn <= 100; turn += 1) {
test(`ZZ note ${turn}`, async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A question and its asker" });
  const asker = {
    ...factsAsker,
    actor: {
      ...factsAsker.actor,
      origin: {
        ...factsAsker.actor.origin,
        tmux: "legion-workspace-for-the-nightly-release-pipeline:12.3",
      },
    },
  };
  const ask = await createAsk(issue.key, { question: "Which store holds the drafts?" }, asker);
  for (const [hasTouch, width, font] of [
    [false, DESKTOP.width, 16],
    [true, 390, 16],
    [true, DESKTOP.width, 16],
    [true, 280, 32],
  ] as const) {
    const alice = await asUser(browser, "alice", { hasTouch });
    try {
      await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      await page.addInitScript(() => {
        navigator.clipboard.writeText = () =>
          document.documentElement.hasAttribute("data-refuse-copies")
            ? Promise.reject(new Error("refused"))
            : Promise.resolve();
        document.execCommand = () => false;
      });
      await page.setViewportSize({ height: DESKTOP.height, width });
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      await nodeRow(page, ask.id).first().focus();
      await openDetails(page);
      const facts = focusedNodeFacts(page);
      await facts
        .getByRole("button", { expanded: false, name: factsAsker.actor.origin.session_title })
        .click();
      await page.evaluate((size) => {
        document.documentElement.style.fontSize = `${size}px`;
      }, font);
      for (const says of ["Copied", "Copy failed"]) {
        await page.evaluate(
          (refuse) => document.documentElement.toggleAttribute("data-refuse-copies", refuse),
          says === "Copy failed"
        );
        for (const copy of ["Copy session ID ", "Copy session title ", "Copy tmux target "]) {
          const button = facts.getByRole("button", { name: new RegExp(`^${copy}`) });
          const part = button.locator("..");
          await button.click();
          const note = part.getByRole("status");
          await expect(note).toHaveText(says);
          const said = `at ${width} px ${hasTouch ? "by touch" : "with a mouse"} with a font of ${font} px, "${says}" of "${copy.trim()}"`;
          const place = () =>
            note.evaluate((el) => {
              const box = el.getBoundingClientRect();
              return [Math.round(box.top), Math.round(box.bottom), innerHeight];
            });
          const before = await place();
          const words = await wordsUnder(note);
          const after = await place();
          expect.soft(words, said).toEqual([]);
          if (font === 32 && says === "Copy failed") {
            await page.waitForTimeout(400);
            console.log(`ZZ ${turn} ${copy.trim()} before=${before} read=${after} later=${await place()} words=${JSON.stringify(words)}`);
          }
          if (says === "Copied") continue;
          expect.soft(await wordsUnder(part.locator("code")), `${said}, its text`).toEqual([]);
        }
      }
    } finally {
      await alice.close();
    }
  }
});
}

test("ZZ end", () => {
  throw new Error("the count ends");
});
