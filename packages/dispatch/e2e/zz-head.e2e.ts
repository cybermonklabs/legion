import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { test } from "./test";
import { asUser } from "./users";

const agent = { actor: { id: "release-bot", kind: "session" as const }, as: "agent" as const };

test("the head of a question at two widths", async ({ browser }) => {
  await createProject({ key: "LDG", name: "Ledger" });
  const ids: Record<string, string> = {};
  for (const [name, title] of [
    ["short", "Ledger cluster move"],
    ["long", "Move the ledger to the new cluster after the mirror has caught up and stayed there for a day"],
  ] as const) {
    const issue = await createIssue({ project: "LDG", spec: "# Ledger\n\nThe mirror moves first.\n", title });
    await patchIssue(issue.key, { assignee: "alice", priority: 1 });
    const ask = await createAsk(
      issue.key,
      {
        options: [
          { description: "The mirror retries for up to 60 seconds.", label: "Keep retrying" },
          { description: "The mirror asks again on its next cycle.", label: "Hand back at once" },
        ],
        question: "Should the mirror keep retrying a refused lease, or hand it back at once?",
      },
      agent
    );
    ids[name] = ask.id;
  }
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  for (const width of [1440, 1920]) {
    await page.setViewportSize({ height: 900, width });
    for (const name of ["short", "long"]) {
      await page.goto("/?assignee=everyone");
      await selectRow(page, ids[name] ?? "");
      await inboxPane(page).getByText("Hand back at once").first().waitFor();
      await page.mouse.move(width / 2, 895);
      await page.waitForTimeout(1500);
      const box = await inboxPane(page).boundingBox();
      if (box === null) throw new Error("no pane");
      const shot = await page.screenshot({
        clip: { height: 330, width: box.width, x: box.x, y: box.y },
      });
      const text = shot.toString("base64");
      for (let at = 0; at < text.length; at += 900) console.log(`PIC ${name}-${width} ${text.slice(at, at + 900)}`);
    }
  }
  await alice.close();
});
