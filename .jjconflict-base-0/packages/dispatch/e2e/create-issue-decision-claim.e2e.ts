/** @stack real the server's search answers the typed title, and the answered ask it lists is its
 *  ranking */
import { answerAsk, createAsk, createIssue, createProject, getIssueDecisions } from "./api";
import { searchable } from "./search";
import { expect, test } from "./test";
import { asUser } from "./users";

const hangarQuestion = "Which zeppelin hangar stores the blimps over winter?";

const mastTitle = "Mooring mast paint rota";

const draftTitle = "Zeppelin hangar for the blimps over winter";

const session = {
  actor: { id: "e2e-decision-claim", kind: "session" as const },
  as: "agent" as const,
};

test("the dialog lists the answered ask it found and claims nothing about what settles the draft", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The mast is repainted each spring, before the sailing season.\n",
    title: mastTitle,
  });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "North" }, { label: "South" }], question: hangarQuestion },
    session
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["North"],
    text: "The north one, which holds them all winter.",
  });
  await searchable(draftTitle, "ask", ask.id);

  await expect
    .poll(async () => (await getIssueDecisions(issue.key)).entries)
    .toMatchObject([
      {
        answer_state: "answered",
        document: null,
        kind: "person",
        node: { id: ask.id, kind: "ask" },
        question: hangarQuestion,
      },
    ]);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();

    await page.locator("body").focus();
    await page.keyboard.press("c");
    const dialog = page.getByRole("dialog", { name: "Create issue" });
    await expect(dialog).toBeVisible();
    const title = dialog.getByRole("textbox", { name: "Title" });
    await expect(title).toBeFocused();
    const related = dialog.getByRole("region", { name: "Related items" });

    await title.fill(draftTitle);

    const item = related.getByRole("link", { name: `${issue.key} ${mastTitle}` });
    await expect(item).toBeVisible();
    await expect(item).toHaveAttribute("href", `/issues/${issue.key}/asks/${ask.id}`);
    await expect(related.getByText("Answered", { exact: true })).toBeVisible();

    await expect(dialog.getByText(/may already answer/iu)).toHaveCount(0);
  } finally {
    await context.close();
  }
});
