/**
 * Every page that draws stored text draws the reading Go sent with it, and parses no markdown in
 * either of the browser's engines.
 *
 * Each row here opens one page of the dashboard, waits for a stored text to be on it - a body
 * formatted, so the row is never a count of a page that drew nothing - and reads the counters
 * `e2e/parse-counting.ts` installs, which say how that count reaches a built page. The last row
 * is the control: the same pages, served with every tree stripped from their answers, draw the
 * same texts by parsing the markdown themselves, and the counter sees those parses.
 *
 * @stack real every row counts what the browser parsed while the page drew a text the live server
 * stored, which is the whole claim: a recording would answer the trees a recording holds rather
 * than the trees this server sends, and its first row seeds the texts the rest of the file counts
 * over, which only a live server does
 */
import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";

import { plannerSession, reviewerSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAgentMessage,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  editArtifact,
  putArchitectureSource,
  reviewArtifact,
  setGatedSteps,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { DONE, selectRow } from "./inbox-pane";
import { modKey } from "./keyboard-palette";
import {
  countParses,
  type ParseCounts,
  readParseCounts,
  rewrittenParseCallSites,
} from "./parse-counting";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { searchable } from "./search";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { asUser } from "./users";

const session = {
  actor: { id: plannerSession.session_id, kind: "session" as const },
  as: "agent" as const,
};

const architecture = {
  "web.md": "---\ntitle: Web\npaths: [packages/web]\n---\nThe **SPA** every reader opens.\n",
};

const searchTerm = "astrolabe";

const quotedBlock = "A **quoted** paragraph of its own.";

const hangarQuestion = "Which zeppelin hangar stores the blimps over winter?";

const relatedDraft = "Zeppelin hangar for the blimps over winter";

interface Seeded {
  readonly answeredAskID: string;
  readonly commentID: string;
  readonly documentSlug: string;
  readonly issueKey: string;
  readonly openAskID: string;
  readonly quotedReference: string;
  readonly targetKey: string;
}

const gateReason = "Name the **rollback** path before this gate opens.";

const untitledReference = "dispatch://role/surveyor";

async function seedStoredTexts(): Promise<Seeded> {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": { contents: "read", files: architecture, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  const source = await syncArchitectureSource("CORE", "legion/arch");
  expect(source.last_error).toBeNull();

  const target = await createIssue({
    project: "CORE",
    spec: "The **target** issue, which a reference previews.\n",
    title: "Reference target",
  });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Plan\n\nThe **spec** of the issue page.\n",
    title: "Stored texts",
  });
  await setGatedSteps("CORE", ["spec"]);
  await reviewArtifact(
    issue.primary_artifact_id,
    { reason: gateReason, state: "changes_requested" },
    { login: "alice" }
  );
  const beside = await createComment(
    issue.key,
    { body: `A **comment** body, beside dispatch://${target.key}.` },
    session
  );
  await sql(
    `create temporary table twin_comment as select * from comments where id = '${beside.id}'`,
    `update twin_comment set id = '${beside.id.slice(0, 8)}-1111-4111-8111-111111111111', body = 'The **twin** of that comment.', created_at = now()`,
    "insert into comments select * from twin_comment",
    "drop table twin_comment"
  );
  await createMessage(issue.key, { body: "A **message** body." }, session);
  const openAsk = await createAsk(issue.key, { question: "An **open** question?" }, session);
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "An **ask** question?" },
    session
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "An **answer** of mine.",
  });
  const sextant = `The **sextant**, per dispatch://${issue.key}`;
  const astrolabe = `The **${searchTerm}**, as ${issue.key} keeps it`;
  const instrument = await createAsk(
    issue.key,
    {
      options: [{ label: sextant }, { label: astrolabe }],
      question: "Which **instrument** takes the altitude?",
    },
    session
  );
  const firstAnswer = await answerAsk(instrument.id, {
    expected_edited_at: null,
    selected: [sextant],
    text: "Whichever is **nearest**, for now.",
  });
  await answerAsk(instrument.id, {
    expected_answer_at: firstAnswer.answer?.at ?? null,
    expected_edited_at: null,
    selected: [astrolabe],
    text: "The **brass** one after all.",
  });
  await createComment(issue.key, {
    ask_id: instrument.id,
    body: "Which **mount** does it take?",
  });
  const thread = await createComment(issue.key, { body: "A **thread** alice opened." });
  await createComment(
    issue.key,
    { body: "A **reply** of the planner's.", reply_to: thread.id },
    session
  );
  await createComment(issue.key, { body: untitledReference, reply_to: thread.id }, session);
  const quoted = await createComment(
    issue.key,
    { body: `First, a line of its own.\n\n${quotedBlock}` },
    session
  );
  const quotedReference = `dispatch://${issue.key}/comment/${quoted.id}#b-b2`;
  await createComment(issue.key, { body: `The detail is in ${quotedReference}.` }, session);
  await setLiveSessions([plannerSession, reviewerSession]);
  await createAgentMessage(plannerSession.session_id, {
    body: "A **direct** message.",
    delivery: "aside",
  });
  await createBroadcast({
    body: "A **broadcast** body.",
    delivery: "aside",
    session_ids: [plannerSession.session_id],
  });

  const document = await createProjectDocument("CORE", {
    content: `# Instruments\n\nThe ${searchTerm} measures altitude.\n`,
    name: "instruments.md",
  });
  await editArtifact(
    document.artifact.id,
    { ops: [{ after: "end", markdown: "A **second** version.\n", op: "insert" }] },
    { as: "agent" }
  );
  const cited = `dispatch://CORE/artifact/${document.artifact.slug}`;
  await createComment(issue.key, { body: `The **readings** are in ${cited}.` }, session);
  await createProjectDocument("CORE", {
    content: `# Logbook\n\nEach **entry** cites ${cited}.\n`,
    name: "logbook.md",
  });

  await createIssueArtifact(issue.key, {
    content: ":::decision{#d1}\n### Store the notices\n\nA **decided** thing.\n:::\n",
    name: "choices.md",
  });

  const mast = await createIssue({
    project: "CORE",
    spec: "The mast is repainted each spring, before the sailing season.\n",
    title: "Mooring mast paint rota",
  });
  const hangarAsk = await createAsk(
    mast.key,
    { options: [{ label: "North" }, { label: "South" }], question: hangarQuestion },
    session
  );
  await answerAsk(hangarAsk.id, {
    expected_edited_at: null,
    selected: ["North"],
    text: "The **northern** one, which holds them all winter.",
  });
  await searchable(searchTerm, "document", document.artifact.id);
  await searchable(searchTerm, "ask", instrument.id);

  return {
    answeredAskID: ask.id,
    commentID: beside.id,
    documentSlug: document.artifact.slug,
    issueKey: issue.key,
    openAskID: openAsk.id,
    quotedReference,
    targetKey: target.key,
  };
}

interface Surface {
  readonly name: string;
  readonly show: (page: Page) => Promise<void>;
}

function bold(page: Page, word: string): Locator {
  return page
    .locator("strong")
    .filter({ hasText: new RegExp(`^${word}$`) })
    .first();
}

function earlierAnswer(page: Page): Locator {
  return page.locator("details strong").filter({ hasText: /^nearest$/ });
}

function surfaces(seeded: Seeded): Surface[] {
  return [
    {
      name: "the issue page",
      show: async (page) => {
        await page.goto(`/issues/${seeded.issueKey}`);
        await expect(bold(page, "spec")).toBeVisible();
        await expect(
          page
            .locator('[data-approval-step-reason="spec"] strong')
            .filter({ hasText: /^rollback$/ })
        ).toBeVisible();
      },
    },
    {
      name: "the decisions panel",
      show: async (page) => {
        await page.goto(`/issues/${seeded.issueKey}/decisions`);
        await expect(bold(page, "decided")).toBeVisible();
      },
    },
    {
      name: "the Inbox",
      show: async (page) => {
        await page.goto("/");
        const row = page.locator(`[data-inbox-row="${seeded.openAskID}"]`);
        await expect(row).toBeVisible();
        await row.click();
        await expect(bold(page, "open")).toBeVisible();
      },
    },
    {
      name: "the activity feed",
      show: async (page) => {
        await page.goto(`/issues/${seeded.issueKey}/activity`);
        await expect(
          page.getByRole("list", { name: "Issue activity" }).getByRole("listitem").first()
        ).toBeVisible();
      },
    },
    {
      name: "a past version",
      show: async (page) => {
        await page.goto(`/projects/CORE/documents/${seeded.documentSlug}?version=1`);
        await expect(
          page.getByRole("region", { name: "Document version 1" }).getByText("Instruments")
        ).toBeVisible();
        const citing = page.getByRole("region", { name: "Referenced by" }).locator("strong");
        await expect(citing.filter({ hasText: /^(readings|entry)$/ })).toHaveCount(2);
      },
    },
    {
      name: "the search palette",
      show: async (page) => {
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press(`${await modKey(page)}+k`);
        const search = page.getByRole("combobox", { name: "Search" });
        await search.fill(searchTerm);
        await expect(
          page.getByRole("dialog", { name: "Search" }).getByRole("option").first()
        ).toBeVisible();
      },
    },
    {
      name: "a reference preview",
      show: async (page) => {
        const short = seeded.commentID.slice(0, 8);
        await page.goto(`/issues/${seeded.issueKey}/comments/${short}`);
        await expect(
          page.getByRole("heading", { name: "Several items match that link" })
        ).toBeVisible();
        await expect(page.getByRole("link", { name: "The twin of that comment." })).toBeVisible();
        await page
          .locator(`a[href="/issues/${seeded.issueKey}/comments/${seeded.commentID}"]`)
          .click();
        await expect(page).toHaveURL(`/issues/${seeded.issueKey}/comments/${seeded.commentID}`);
        await expect(earlierAnswer(page)).toBeAttached();
        await page.getByRole("link", { name: "Reference target" }).first().hover();
        await expect(page.getByRole("tooltip")).toContainText(seeded.targetKey);
      },
    },
    {
      name: "a block reference's card",
      show: async (page) => {
        await page.goto(`/issues/${seeded.issueKey}/conversation`);
        await expect(earlierAnswer(page)).toBeAttached();
        await page.locator(`a[data-dispatch-ref="${seeded.quotedReference}"]`).first().hover();
        const card = page.getByRole("tooltip");
        await expect(card.locator("strong").filter({ hasText: /^quoted$/ })).toBeVisible();
      },
    },
    {
      name: "Done",
      show: async (page) => {
        await page.goto(DONE);
        await selectRow(page, seeded.answeredAskID);
        await expect(bold(page, "answer")).toBeVisible();
      },
    },
    {
      name: "the Replies page",
      show: async (page) => {
        await page.goto("/replies");
        await expect(bold(page, "reply")).toBeVisible();
        await expect(
          page.getByRole("region", { name: "References" }).getByText(untitledReference)
        ).toBeVisible();
      },
    },
    {
      name: "the Agents page",
      show: async (page) => {
        await page.goto("/agents");
        await page.getByRole("button", { exact: true, name: plannerSession.title }).click();
        await page.getByRole("button", { name: /^Show \d+ older$/ }).click();
        await expect(bold(page, "direct")).toBeVisible();
      },
    },
    {
      name: "the Broadcasts page",
      show: async (page) => {
        await page.goto("/agents/broadcasts");
        await expect(bold(page, "broadcast")).toBeVisible();
      },
    },
    {
      name: "a component's page",
      show: async (page) => {
        await page.goto("/projects/CORE/architecture?component=web");
        await expect(bold(page, "SPA")).toBeVisible();
      },
    },
    {
      name: "the architecture page, into a component",
      show: async (page) => {
        await page.goto("/projects/CORE/architecture");
        await page
          .getByRole("list", { name: "Components" })
          .getByRole("link", { exact: true, name: "Web" })
          .click();
        await expect(bold(page, "SPA")).toBeVisible();
      },
    },
    {
      name: "the related panel",
      show: async (page) => {
        await page.goto("/");
        await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press("c");
        const dialog = page.getByRole("dialog", { name: "Create issue" });
        await expect(dialog).toBeVisible();
        await dialog.getByRole("textbox", { name: "Title" }).fill(relatedDraft);
        await expect(dialog.getByText("Answered", { exact: true })).toBeVisible();
        await expect(dialog).not.toContainText("The northern one, which holds them all winter.");
      },
    },
  ];
}

interface SurfaceParses extends ParseCounts {
  readonly surface: string;
}

async function parsesOf(context: BrowserContext, surface: Surface): Promise<SurfaceParses> {
  const page = await context.newPage();
  try {
    try {
      await surface.show(page);
    } catch (cause) {
      const said = cause instanceof Error ? cause.message : String(cause);
      throw new Error(`${surface.name} drew no stored text: ${said}`, { cause });
    }
    await expect(
      page.getByText(/Could not load/),
      `${surface.name} drew an error in place of its document`
    ).toHaveCount(0);
    return { ...(await readParseCounts(page)), surface: surface.name };
  } finally {
    await page.close();
  }
}

test.beforeEach(async () => {
  await resetDatabase();
});

test("no page that draws stored text parses markdown in either browser engine", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "one engine proves what the pages parse");
  test.setTimeout(310_000);
  const seeded = await seedStoredTexts();
  const alice = await asUser(browser, "alice");
  await countParses(alice);
  try {
    const pages = surfaces(seeded);
    expect(pages).toHaveLength(15);
    const counted = [];
    for (const surface of pages) counted.push(await parsesOf(alice, surface));
    expect(counted).toEqual(
      pages.map((surface) => ({ display: 0, editor: 0, surface: surface.name, workerRequests: 0 }))
    );
    expect(rewrittenParseCallSites(alice)).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

test("the counter sees the parse a text served with no reading costs", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the control runs where the rows run");
  test.setTimeout(310_000);
  const seeded = await seedStoredTexts();
  const alice = await asUser(browser, "alice");
  await countParses(alice);
  await serveWithoutDisplayTrees(alice);
  try {
    const pages = surfaces(seeded);
    expect(pages).toHaveLength(15);
    const counted = [];
    for (const surface of pages) counted.push(await parsesOf(alice, surface));
    expect(counted.find((page) => page.surface === "the issue page")?.display).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});
