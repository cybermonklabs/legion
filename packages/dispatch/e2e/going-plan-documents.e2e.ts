/** @stack real A new document of a project, which the real server's planner plans with the stand-in
 *  decision and prose models: before approval its row says what it uploads, to which project, and
 *  that the document stays after Undo. */
import { createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import { ask, bar, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

const name = "harbour-runbook.md";
const content = "# Harbour runbook\n\nCheck the tide before the ferry leaves.\n";

test("a new document of a project says before approval where it goes and that it stays after Undo", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "HARB", name: "Harbour" });
  await setDecisions({
    picks: { "path:key": "HARB", route: "POST /api/v2/projects/{key}/artifacts", wants: "do" },
    yes: ["touch:name", "touch:content"],
  });
  await setModelRules([
    {
      contains: "You write the words of one write",
      reply: { text: JSON.stringify({ content, name }) },
    },
  ]);
  await page.goto("/projects/HARB");
  await openBar(page);
  await ask(page, "Add a harbour runbook to this project: check the tide before the ferry leaves");

  const row = bar(page)
    .getByRole("region", { name: "Plan" })
    .locator("[data-plan-row]")
    .filter({ hasText: "Upload a document to" });
  await expect(row, "the row of the new document").toHaveCount(1);
  await expect(row, "the project the document goes to").toContainText(
    "Upload a document to “Harbour”"
  );
  await expect
    .poll(
      async () => {
        const boxes = await row
          .getByRole("textbox")
          .evaluateAll((fields) =>
            fields.map((field) => (field as HTMLInputElement | HTMLTextAreaElement).value)
          );
        return [await row.textContent(), ...boxes].join("\n");
      },
      { message: "the new document's name in its row" }
    )
    .toContain(name);
  await expect(row.locator("[data-plan-lasting]"), "what Undo leaves of the row").toHaveText(
    "Stays after Undo"
  );
});
