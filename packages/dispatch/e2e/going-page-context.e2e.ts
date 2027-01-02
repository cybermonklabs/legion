/** @stack real What the page gives a run of the real server's planner: the issues ticked on a list,
 *  the text selected in a spec or a project's document with its blocks, the session an agent's page
 *  shows, and the page a follow-up from the panel is sent on, with stand-ins for its two models; and
 *  the Ctrl+K that opens the bar over a selection in an editable spec once its address box is open,
 *  or at once at a caret. */
import { listedSession, setLiveSessions } from "./agents";
import { createIssue, createProject, createProjectDocument } from "./api";
import { blockId, documentEditor, openSpec, placeCaret, selectEditorQuote } from "./editor";
import { setDecisions } from "./fake-decider-helpers";
import { panel } from "./going-agent-helpers";
import { ask, bar, needsStandIns, openBar, planRow } from "./going-plan-helpers";
import { modKey } from "./keyboard-palette";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";

interface SentContext {
  readonly blocks?: readonly string[];
  readonly issue?: string;
  readonly issues?: readonly string[];
  readonly project?: string;
  readonly selection?: string;
  readonly session?: string;
}

function contextsSent(
  page: Page,
  change: (context: SentContext) => SentContext = (context) => context
): Promise<SentContext[]> {
  const sent: SentContext[] = [];
  return page
    .route("**/api/v2/going-runs", async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      const body = route.request().postDataJSON() as { context?: SentContext };
      const context = body.context ?? {};
      sent.push(context);
      await route.continue({ postData: JSON.stringify({ ...body, context: change(context) }) });
    })
    .then(() => sent);
}

function steps(page: Page): Locator {
  return bar(page).getByTestId("plan-run");
}

test("a run carries the issues ticked on the list, and the planner leaves out a ticked issue the person may not read", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "FERRY", name: "Ferry" });
  const ferry = (await createIssue({ project: "FERRY", title: "Ferry work" })).key;
  const pier = (await createIssue({ project: "FERRY", title: "Pier work" })).key;
  await createProject({ key: "VAULT", name: "Vault" });
  const vault = (await createIssue({ project: "VAULT", title: "Vault work" })).key;
  await sql(
    "update projects set owner = 'bob@example.com', visibility = 'private' where key = 'VAULT'"
  );
  expect(
    (await page.request.get(`/api/v2/issues/${vault}`)).status(),
    `control: the person cannot read ${vault}`
  ).toBe(404);
  await setDecisions({ picks: { "status:*": "done" }, yes: ["op:status", "selected"] });
  const sent = await contextsSent(page, (context) => ({
    ...context,
    issues: [...(context.issues ?? []), vault],
  }));

  await page.goto("/projects/FERRY/issues");
  await page.getByRole("checkbox", { name: `Select ${ferry}` }).check();
  await page.getByRole("checkbox", { name: `Select ${pier}` }).check();
  await openBar(page);
  await ask(page, "close these");
  expect(
    sent.map((context) => context.issues),
    "the issues the page ticked"
  ).toEqual([[ferry, pier]]);

  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a row for each readable ticked issue").toHaveCount(2);
  await expect(planRow(plan, ferry)).toBeVisible();
  await expect(planRow(plan, pier)).toBeVisible();
  await expect(planRow(plan, vault), "no row on the issue the person may not read").toHaveCount(0);
  await expect(steps(page), "what the run says it left out").toContainText(
    `Left out: ${vault}, which you selected and I cannot find`
  );
  await expect(steps(page), "nothing of the unreadable issue").not.toContainText("Vault work");
});

test("the text selected in a spec reaches the planner, and a follow-up from the panel on another page carries that page instead", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "FERRY", name: "Harbour" });
  const work = (await createIssue({ project: "FERRY", title: "Ferry work" })).key;
  const timetable = await createIssue({
    project: "FERRY",
    spec: "The ferry leaves at noon.\n\nIt returns at dusk.\n",
    title: "Ferry timetable",
  });
  const block = await blockId(timetable.primary_artifact_id, "The ferry leaves at noon.");
  await setDecisions({ picks: { "status:*": "done" }, yes: ["op:status"] });
  const sent = await contextsSent(page);

  await openSpec(page, timetable.key, "The ferry leaves at noon.");
  await selectEditorQuote(page, "leaves at noon");
  const mod = await modKey(page);
  const address = page.getByRole("dialog", { name: "Link address" });
  await page.keyboard.press(`${mod}+k`);
  await expect(address, "the address box after the first Ctrl+K over the selection").toBeVisible();
  await page.keyboard.press(`${mod}+k`);
  await expect(bar(page), "the bar after the second Ctrl+K").toBeVisible();
  await expect(address, "the address box after the second Ctrl+K").toBeHidden();
  await ask(page, `close ${work}`);
  expect.soft(sent[0], "the selection and its block, sent from the spec").toMatchObject({
    blocks: [expect.stringMatching(new RegExp(`^dispatch://${timetable.key}/spec#b-${block}$`))],
    issue: timetable.key,
    selection: "leaves at noon",
  });
  await expect
    .soft(steps(page), "the planner read the blocks that hold the selection")
    .toContainText("Read the selected text");

  await bar(page).getByRole("button", { name: "Keep at the side" }).click();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("link", { name: /Harbour/u })
    .click();
  await page
    .getByRole("main")
    .getByRole("link", { name: /Ferry work/u })
    .click();
  await expect(
    page.getByRole("main").getByRole("heading", { name: /Ferry work/u }),
    "the other issue's page, opened without a fresh page load"
  ).toBeVisible();
  await expect(panel(page), "the conversation after the page moved").toBeVisible();

  const follow = page.waitForRequest(
    (request) =>
      request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs"
  );
  const box = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await box.fill("and leave its priority alone");
  await box.press("Enter");
  await follow;
  await expect.poll(() => sent.length, "the follow-up's request").toBe(2);
  expect
    .soft(sent[1], "the follow-up carries the page it was sent on, and no earlier selection")
    .toMatchObject({ blocks: [], issue: work, project: "FERRY", selection: "" });
});

test("with no text selected in an editable spec, one Ctrl+K opens the bar and no address box", async ({
  page,
}) => {
  await createProject({ key: "QUAY", name: "Quay" });
  const notes = await createIssue({
    project: "QUAY",
    spec: "The quay opens at dawn.\n",
    title: "Quay notes",
  });
  await openSpec(page, notes.key, "The quay opens at dawn.");
  await placeCaret(page, "after", "opens");
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(bar(page), "the bar after one Ctrl+K at a caret").toBeVisible();
  await expect(
    page.getByRole("dialog", { name: "Link address" }),
    "no address box at a caret"
  ).toHaveCount(0);
});

test("the text selected on a project's document reaches the planner with its block and its project", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "FERRY", name: "Harbour" });
  const work = (await createIssue({ project: "FERRY", title: "Ferry work" })).key;
  const { artifact } = await createProjectDocument("FERRY", {
    content: "The ferry leaves at noon.\n\nIt returns at dusk.\n",
    name: "Timetable",
  });
  const block = await blockId(artifact.id, "The ferry leaves at noon.");
  await setDecisions({ picks: { "status:*": "done" }, yes: ["op:status"] });
  const sent = await contextsSent(page);

  await page.goto(`/projects/FERRY/documents/${artifact.slug}`);
  await expect(documentEditor(page), "the document's text").toContainText(
    "The ferry leaves at noon."
  );
  await selectEditorQuote(page, "leaves at noon");
  const mod = await modKey(page);
  const address = page.getByRole("dialog", { name: "Link address" });
  await page.keyboard.press(`${mod}+k`);
  await expect(address.or(bar(page)), "what the first Ctrl+K opened").toBeVisible();
  if (await address.isVisible()) await page.keyboard.press(`${mod}+k`);
  await expect(bar(page), "the bar over the selection").toBeVisible();
  await ask(page, `close ${work}`);
  expect(sent[0], "the selection, its block and the project, sent from the document").toMatchObject(
    {
      blocks: [
        expect.stringMatching(
          new RegExp(`^dispatch://FERRY/artifact/${artifact.slug}#b-${block}$`)
        ),
      ],
      project: "FERRY",
      selection: "leaves at noon",
    }
  );
});

test("a request from an agent's page carries the session the page shows, from the bar and from a follow-up in the panel", async ({
  page,
}) => {
  needsStandIns();
  const session = "ses_pagecontext01";
  await setLiveSessions([listedSession(session, "Navigator")]);
  await createProject({ key: "FERRY", name: "Harbour" });
  const work = (await createIssue({ project: "FERRY", title: "Ferry work" })).key;
  const pier = (await createIssue({ project: "FERRY", title: "Pier work" })).key;
  await setDecisions({ picks: { "status:*": "done" }, yes: ["op:status"] });
  const sent = await contextsSent(page);

  await page.goto(`/agents/${session}/live`);
  await expect(page, "the agent's page").toHaveURL(new RegExp(`/agents/${session}/live`, "u"));
  await openBar(page);
  await ask(page, `close ${work}`);
  expect(sent[0], "the session the page shows, sent from the bar").toMatchObject({ session });

  await bar(page).getByRole("button", { name: "Keep at the side" }).click();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  const box = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await box.fill(`and close ${pier} too`);
  await box.press("Enter");
  await expect.poll(() => sent.length, "the follow-up's request").toBe(2);
  expect(sent[1], "the session the page shows, sent from the panel").toMatchObject({ session });
});
