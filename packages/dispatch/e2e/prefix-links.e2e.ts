/** @stack real `sql`-forged id twins and the server's short-id resolution */
import {
  createArtifactAsk,
  createComment,
  createProjectDocument,
  editAsk,
  getArtifactBlocks,
  getArtifactText,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import { insertItems } from "./hand-written-rows";
import { marginShell } from "./issue-page";
import {
  ANCHOR,
  conversationTurn,
  REFERENCE_AGENT_TITLE,
  type ReferenceWorld,
  referenceAgent,
  seedReferenceWorld,
} from "./reference-surfaces";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

test.setTimeout(180_000);

const SHORT = 8;

function short(id: string): string {
  return id.slice(0, SHORT);
}

async function twinComment(id: string, body: string): Promise<string> {
  const twin = `${short(id)}-1111-4111-8111-111111111111`;
  await insertItems(
    `create temporary table twin_comment as select * from comments where id = '${id}'`,
    `update twin_comment set id = '${twin}', body = '${body}', created_at = now(), node_kind = null, node_address = null`,
    "insert into comments select * from twin_comment",
    "drop table twin_comment"
  );
  return twin;
}

async function blockBelowTheFold(world: ReferenceWorld): Promise<string> {
  const { markdown } = await getArtifactText(world.host.primary_artifact_id);
  const blocks = await getArtifactBlocks(world.host.primary_artifact_id);
  const filler = blocks.filter((block) =>
    markdown.slice(block.from, block.to).startsWith("Filler paragraph ")
  );
  const last = filler.at(-1);
  if (last === undefined) {
    throw new Error("setup: the host's spec holds no filler paragraph");
  }
  return last.id;
}

async function expectOpenedItem(scope: Locator, id: string): Promise<void> {
  const item = scope.locator(`[data-margin-item="${id}"]`);
  await expect(item).toHaveAttribute("aria-current", "true");
  await expect(item).toBeInViewport();
}

test("an item address that writes its id short opens the item and is replaced by the whole id", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const rows = [
    { kind: "ask", segment: "asks", shown: "Which cache backs the rollout?", turn: "ask" },
    {
      kind: "comment",
      segment: "comments",
      shown: "The rollout waits on the cache.",
      turn: "comment",
    },
    { kind: "message", segment: "messages", shown: "The cache is warm now.", turn: "comment" },
  ] as const;

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const { kind, segment, shown, turn } of rows) {
      const whole = world.items[kind].id;
      const path = (id: string) => `/issues/${world.host.key}/${segment}/${id}`;
      await page.goto(path(short(whole)));
      await expect(page, kind).toHaveURL(path(whole));
      await expect(conversationTurn(page, turn, whole), kind).toContainText(shown);
    }
  } finally {
    await context.close();
  }
});

test("a spec address that writes an anchored comment's id short opens it and is replaced by the whole id", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const anchored = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Anchored on the first line." },
    referenceAgent
  );
  expect(anchored.anchor?.quote).toBe(ANCHOR);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const address = `/issues/${world.host.key}/spec?comment=`;
    await page.goto(`${address}${short(anchored.id)}`);
    await expectOpenedItem(marginShell(page), anchored.id);
    await expect(page).toHaveURL(`${address}${anchored.id}`);
  } finally {
    await context.close();
  }
});

test("a project document's address that writes an ask's id short opens it and is replaced by the whole id", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const document = await createProjectDocument(
    world.host.project,
    { content: "# Handbook\n\nHow the cache is warmed.\n", name: "handbook.md" },
    referenceAgent
  );
  const ask = await createArtifactAsk(
    document.artifact.id,
    { question: "Who warms the cache on a Sunday?" },
    referenceAgent
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const address = `/projects/${world.host.project}/documents/${document.artifact.slug}?ask=`;
    await page.goto(`${address}${short(ask.id)}`);
    await expectOpenedItem(page.getByTestId("margin-sheet"), ask.id);
    await expect(page).toHaveURL(`${address}${ask.id}`);
  } finally {
    await context.close();
  }
});

test("a document address whose block fragment writes the block's id short opens the document at that block", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const block = await blockBelowTheFold(world);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const address = `/issues/${world.host.key}/spec#b-`;
    await page.goto(`${address}${short(block)}`);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page).locator(`[data-block-id="${block}"]`)).toBeInViewport();
    await expect(page).toHaveURL(`${address}${block}`);
  } finally {
    await context.close();
  }
});

test("an id prefix two comments carry lists both, each opening its own, and one no item carries shows the not-found view", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const first = world.items.comment;
  const twin = await twinComment(first.id, "The second comment the prefix names.");
  const prefix = short(first.id);
  const matches = `/issues/${world.host.key}/comments/${prefix}`;
  const nothing = `${prefix.slice(0, 7)}${prefix.slice(7) === "f" ? "0" : "f"}`;
  const bodies: Record<string, string> = {
    [first.id]: "The rollout waits on the cache.",
    [twin]: "The second comment the prefix names.",
  };

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(matches);
    await expect(
      page.getByRole("heading", { name: "Several items match that link" })
    ).toBeVisible();
    await expect(page).toHaveURL(matches);
    const listed = page.locator(`a[href^="/issues/${world.host.key}/comments/"]`);
    await expect(listed).toHaveCount(2);
    const shown = await listed.evaluateAll((links) =>
      links.map((link) => [link.getAttribute("href") ?? "", link.textContent ?? ""])
    );
    expect(
      Object.fromEntries(shown.map(([href, text]) => [(href ?? "").split("/").pop(), text]))
    ).toEqual(bodies);

    for (const id of Object.keys(bodies)) {
      await page.goto(matches);
      await page.locator(`a[href="/issues/${world.host.key}/comments/${id}"]`).click();
      await expect(page).toHaveURL(`/issues/${world.host.key}/comments/${id}`);
      await expect(conversationTurn(page, "comment", id)).toBeVisible();
    }

    await page.goto(`/issues/${world.host.key}/comments/${nothing}`);
    await expect(page.getByRole("heading", { name: "Comment not found" })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a comment that writes an ask's id short reads as the ask's citation, opens it, and its peek follows an edit of the question with no reload", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const ask = world.items.ask;
  const reference = `dispatch://${world.host.key}/ask/${short(ask.id)}`;
  const comment = await createComment(
    world.host.key,
    { body: `Settled in ${reference} already.` },
    referenceAgent
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const link = conversationTurn(page, "comment", comment.id).locator(
      `a[data-dispatch-ref="${world.items.ask.reference}"]`
    );
    const citation = `${world.host.key} · question by ${REFERENCE_AGENT_TITLE}`;
    await expect(link).toHaveText(citation);
    await page.evaluate(() => {
      document.documentElement.dataset.e2eNoReload = "kept";
    });
    await editAsk(ask.id, { question: "Which cache backs the rollout now?" }, referenceAgent);
    await link.hover();
    const card = page.locator("#ref-preview");
    await expect(card).toContainText("Which cache backs the rollout now?");
    await expect(link).toHaveText(citation);
    await expect(page.locator("html")).toHaveAttribute("data-e2e-no-reload", "kept");

    await link.click();
    await expect(page).toHaveURL(`/issues/${world.host.key}/asks/${ask.id}`);
    await expect(conversationTurn(page, "ask", ask.id)).toContainText(
      "Which cache backs the rollout now?"
    );
  } finally {
    await context.close();
  }
});
