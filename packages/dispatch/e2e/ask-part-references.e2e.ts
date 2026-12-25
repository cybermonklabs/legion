/** @stack real the reference and backlink index the server builds from the write */
import { createAsk, createComment, createIssue, createProject, getAsk } from "./api";
import { openIssueDetails } from "./issue-details";
import { expectIssueReference } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";

const AGENT_TITLE = "Ask planner";
const agent = {
  actor: { id: "e2e-ask-parts", kind: "session" as const, origin: { session_title: AGENT_TITLE } },
  as: "agent" as const,
};

test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

async function openCard(page: Page, link: Locator): Promise<Locator> {
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  return card;
}

test("a reference to an ask's option in a comment is a link that opens the ask at that part", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Ask part references" });
  const ask = await createAsk(
    issue.key,
    {
      options: [
        { description: "Ship at the start of the week.", label: "Monday" },
        { description: "Ship once the review lands.", label: "Tuesday" },
      ],
      question:
        "The release train ships the reference graph. Monday ships it before the week's reviews " +
        "and holds nothing; Tuesday waits on the review that lands Monday evening. Which day " +
        "does it ship on? Recommendation: Monday, so a reader has the graph for the reviews.",
    },
    agent
  );
  const read = await getAsk(ask.id);
  const option = (read.ask.options ?? [])[1];
  expect(
    option?.id,
    "the ask's read names the part each of its options is stored as"
  ).toBeDefined();
  const part = option?.id ?? "";
  const optionText = "Tuesday — Ship once the review lands.";
  const reference = `dispatch://${issue.key}/ask/${ask.id}#b-${part}`;
  const source = await createComment(issue.key, { body: `We take ${reference}.` }, agent);
  await page.goto(`/issues/${issue.key}/comments/${source.id}`);
  const turns = page.locator(`[data-thread-entry="${source.id}"]`);
  const link = turns.getByRole("link", { name: `${issue.key} · question by ${AGENT_TITLE}` });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("data-dispatch-ref", reference);
  await expect(link).toHaveAttribute(
    "href",
    `/issues/${issue.key}/asks/${ask.id}#b-${encodeURIComponent(part)}`
  );

  const card = await openCard(page, link);
  await expect(card).toContainText(`${issue.key} · Ask`);
  await expect(card).toContainText(optionText);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip")).toHaveCount(0);

  await link.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/asks/${ask.id}#b-${encodeURIComponent(part)}`);
  const turn = page.locator(`[data-thread-entry="${ask.id}"][aria-current="true"]`);
  await expect(turn).toBeVisible();
  await expect(turn).toBeInViewport();
  await expect(turn).toContainText("Tuesday");
  await expect(turn).toContainText("Ship once the review lands.");

  await page.reload();
  await expect(page).toHaveURL(`/issues/${issue.key}/asks/${ask.id}#b-${encodeURIComponent(part)}`);
  await expect(turn).toBeInViewport();
  await expect(turn).toContainText("Ship once the review lands.");
});

test("the backlink an ask's option writes names the ask as its source, not an artifact", async ({
  page,
}) => {
  const target = await createIssue({ project: "CORE", title: "Target of an option's link" });
  const source = await createIssue({ project: "CORE", title: "Asking issue" });
  const ask = await createAsk(
    source.key,
    {
      options: [
        { description: "Ship the reference graph now.", label: "Ship" },
        { description: `Hold until dispatch://${target.key} ships.`, label: "Wait" },
      ],
      question:
        "The reference graph ships this week, and the issue it depends on has not landed. Ship " +
        "now and backfill, or wait for it? Recommendation: ship now, so the graph is readable " +
        "while the reviews run.",
    },
    agent
  );
  const optionText = `Wait — Hold until ${target.key} ships.`;

  await page.goto(`/issues/${target.key}`);
  const header = page.getByTestId("issue-header");
  await openIssueDetails(page);
  await header.getByRole("button", { name: /^Referenced by/ }).click();
  const references = header.getByRole("region", { name: "Referenced by" });

  const askSource = references.getByRole("link", { name: `Ask · ${source.key}` });
  await expect(askSource).toBeVisible();
  await expect(references.getByText(/^Artifact · /)).toHaveCount(0);
  await expect(references.locator(".dispatch-markdown")).toHaveText(optionText);
  await expectIssueReference(
    references.locator(`.dispatch-markdown a[data-dispatch-ref="dispatch://${target.key}"]`),
    target
  );
  await expect(askSource).toHaveCount(1);

  const read = await getAsk(ask.id);
  const option = (read.ask.options ?? [])[1];
  expect(
    option?.id,
    "the ask's read names the part each of its options is stored as"
  ).toBeDefined();
  await expect(askSource).toHaveAttribute(
    "href",
    `/issues/${source.key}/asks/${ask.id}#b-${encodeURIComponent(option?.id ?? "")}`
  );
});
