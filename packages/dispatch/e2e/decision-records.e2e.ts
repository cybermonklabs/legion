/** @stack real Keep and Change are writes, and "out of date" is the server's judgement */
import { REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { STOP_TRYING_LABEL } from "../web/src/features/writes/write-words";
import { createIssue, createProject, editArtifact, getArtifact, listComments } from "./api";
import { blockId } from "./editor";
import { pendingWrites } from "./keyed-writes";
import { goOffline } from "./offline-writes";
import { runPast } from "./page-clock";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { expect, test } from "./test";

// The decision records end to end, against the real server: an agent writes a `decision` block
// in the spec's `## Decisions` part that shaped two spec blocks, and a person reads it on the
// Spec tab beside those blocks and on the Decisions tab, answers it with Keep and Change, and
// sees each block the decision has changed since marked out of date until that block changes too.
//
// Every block id comes from `GET /api/v1/artifacts/<id>/blocks` (`blockId`), never from a guess,
// and every seed goes through the API the agent uses. Each write the agent makes goes over the
// agent bearer (`{ as: "agent" }`), so a decision's `decided_by` names the seed's session and it
// waits for the reader's review under "Waiting for your review": a decision alice wrote would be
// hers, under "Your decisions", waiting for nobody's review.

const STALE_TITLE = "A decision that shaped this block changed after it.";
const DECISION = "Store notices in a table";
const REASON = "Chosen for the simplest storage.";
/** The decision whose text is no plain paragraph: a list below its heading, with a reference in
 *  one item and an issue key in the other. */
const LISTED = "Name the notice store";
const LISTED_OPENING = "Notices live in a table, as";
const LISTED_CHANGE = "Measure the file store first.";

/** The spec's `## Decisions` part holding one `decision` block: its heading, its body and the
 *  spec blocks it shaped, as `block[]` pointers. */
function decisionsPart(id: string, heading: string, body: string, shaped: string[] = []): string {
  const pointers = shaped.length === 0 ? "" : ` shaped="${shaped.join(" ")}"`;
  return `## Decisions\n\n:::decision{#${id}${pointers}}\n### ${heading}\n\n${body}\n:::\n`;
}

// @pr: The Decisions tab's only row: a decision links the spec blocks it shaped, goes out of date with them, and takes Keep and Change.
test("a decision links the spec blocks it shaped, goes out of date with them, and takes Keep and Change @pr", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n\nStore each notice.\n\nShow the newest first.\n",
    title: "Decision records",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  const stored = await blockId(spec.id, "Store each notice.");
  const newest = await blockId(spec.id, "Show the newest first.");
  const reference = `dispatch://${issue.key}/spec`;
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart("d1", DECISION, REASON, [
            `${reference}#b-${stored}`,
            `${reference}#b-${newest}`,
          ]),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );

  // The Spec tab: the decision is a margin card beside each block it shaped, and no block is out
  // of date yet. A card is the margin item `decision:<node id>:<spec node id>`
  // (`web/src/features/margin/useMarginItems.ts`), and a spec node's id is the spec's and the
  // block's: `<KEY>/spec#<block id>`.
  await page.goto(`/issues/${issue.key}/spec`);
  const cards = page.getByRole("article", { name: `Decision: ${DECISION}` });
  await expect(cards).toHaveCount(2);
  await expect(page.locator(`[data-margin-item$=":${issue.key}/spec#${stored}"]`)).toHaveCount(1);
  await expect(page.locator(`[data-margin-item$=":${issue.key}/spec#${newest}"]`)).toHaveCount(1);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(0);

  // The Decisions tab lists it under the reader's review, with both blocks and neither out of
  // date.
  await page.goto(`/issues/${issue.key}/decisions`);
  const waiting = page.getByRole("region", { name: "Waiting for your review" });
  await expect(waiting.getByRole("heading", { name: DECISION })).toBeVisible();
  await expect(waiting.getByText("out of date")).toHaveCount(0);

  // Change opens the composer on the decision's own text and posts a comment anchored to it.
  await waiting.getByRole("button", { name: "Change" }).click();
  const composer = page.getByRole("form", { name: `Change ${DECISION}` });
  await expect(composer.getByTestId("decision-quote")).toContainText(REASON);
  await composer.getByRole("textbox").fill("Measure the file store first.");
  await composer.getByRole("button", { name: "Send change" }).click();
  await expect(composer).toBeHidden();

  // The agent changes the decision's text: both blocks it shaped are out of date, on the
  // Decisions tab and as a mark on the Spec tab.
  await editArtifact(
    spec.id,
    {
      ops: [{ find: REASON, op: "replace", with: `${REASON} Measured against the file store.` }],
      summary: "measured",
    },
    { as: "agent" }
  );
  await page.goto(`/issues/${issue.key}/decisions`);
  await expect(page.getByText("out of date")).toHaveCount(2);
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(2);

  // The agent changes one of those spec blocks: its mark goes and the other stays.
  await editArtifact(
    spec.id,
    {
      ops: [{ find: "Store each notice.", op: "replace", with: "Store each notice in a table." }],
      summary: "stored",
    },
    { as: "agent" }
  );
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(page.locator(`[title="${STALE_TITLE}"]`)).toHaveCount(1);
  await page.goto(`/issues/${issue.key}/decisions`);
  await expect(page.getByText("out of date")).toHaveCount(1);

  // Keep records the reader's agreement: the decision leaves the section that waits for it and
  // stands under the decisions that are theirs.
  await page
    .getByRole("region", { name: "Waiting for your review" })
    .getByRole("button", { name: "Keep" })
    .click();
  await expect(
    page.getByRole("region", { name: "Waiting for your review" }).getByRole("heading", {
      name: DECISION,
    })
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Your decisions" }).getByRole("heading", { name: DECISION })
  ).toBeVisible();
});

// The same tab for a decision whose text the server read into a tree with more in it than one
// paragraph: a list of two items that cites the spec and names an issue key. The tab draws that
// tree, so what it draws and what it quotes both come from the server's reading, and the quote
// has to be the words that reading flattens to - one space where one list item ends and the
// next begins (`pmdoc.buildFlattenedText`) - or the server finds nothing to anchor the Change
// on and refuses it.
// @pr: The Decisions tab draws a decision written as a list, keeps its link and its key, and anchors its Change on the words the server flattens that list to.
test("a decision written as a list keeps its link and its key, and anchors its Change on the words that list flattens to @pr", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n\nStore each notice.\n",
    title: "Decisions written as a list",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  const reference = `dispatch://${issue.key}/spec`;
  // The markdown an agent writes and the words the server matches a quote against differ by
  // exactly what this row is about: the link's target and the backticks around the key are the
  // markdown's alone, and the end of the first item is one space from the start of the second.
  const list = [
    `- ${LISTED_OPENING} [the spec](${reference}) asks.`,
    `- A \`${issue.key}\`-style key names where each notice came from.`,
  ].join("\n");
  const words = `${LISTED_OPENING} the spec asks. A ${issue.key}-style key names where each notice came from.`;
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart("d2", LISTED, `${list}\n\nNothing else about a notice changes.`),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );
  const listBlock = await blockId(spec.id, list);

  await page.goto(`/issues/${issue.key}/decisions`);
  const card = page
    .getByRole("region", { name: "Waiting for your review" })
    .locator("[data-decision]");
  await expect(card.getByRole("heading", { name: LISTED })).toBeVisible();

  // The list is drawn as a list: one item each, both readable, rather than one run of words.
  const items = card.getByRole("listitem");
  await expect(items).toHaveCount(2);
  await expect(items.first()).toContainText(LISTED_OPENING);
  await expect(items.last()).toHaveText(
    `A ${issue.key}-style key names where each notice came from.`
  );

  // The reference is a link into the app and the key stands in a code span, both of which the
  // reading takes from the decision's own markdown: the words of a block hold neither a link's
  // target nor the backticks that end a key.
  await expect(card.locator(`a[data-dispatch-ref="${reference}"]`)).toHaveAttribute(
    "href",
    `/issues/${issue.key}/spec`
  );
  await expect(card.locator("code")).toHaveText(issue.key);

  // Change quotes that first block as the server flattens it, and the server finds those words
  // in the spec's own text: the comment it writes is anchored to the list block the quote names,
  // which a quote with its items run together would never have reached.
  await card.getByRole("button", { name: "Change" }).click();
  const composer = page.getByRole("form", { name: `Change ${LISTED}` });
  await expect(composer.getByTestId("decision-quote")).toHaveText(words);
  await composer.getByRole("textbox").fill(LISTED_CHANGE);
  await composer.getByRole("button", { name: "Send change" }).click();
  await expect(composer).toBeHidden();
  await expect
    .poll(async () => {
      const comments = await listComments(issue.key, spec.id);
      return comments.find((comment) => comment.body === LISTED_CHANGE)?.anchor;
    })
    .toMatchObject({ block_id: listBlock, orphaned: false, quote: words });
});

// The same decision from a server that answers no reading of its text, which is what a pod of
// the build before this one serves during a rolling deploy: every `*_tree` member is taken out
// of the answers, as `parse-count.e2e.ts`'s own control takes them out. The tab then splits the
// markdown itself, as the margin card does, so each block is drawn once, with its own text and
// nothing else. The reading this row refuses is the one two rounds of an earlier change got
// wrong: a body handed a text that is not its own draws that whole text in every slot.
// @pr: The Decisions tab of an answer with no reading draws each block once, with its own text.
test("a decision whose answer carries no reading is drawn block by block @pr", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n",
    title: "Decisions with no reading",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  await editArtifact(
    spec.id,
    {
      ops: [
        {
          after: "end",
          markdown: decisionsPart(
            "d3",
            LISTED,
            "Notices live in a table.\n\nUnsure: the index may be slow."
          ),
          op: "insert",
        },
      ],
      summary: "decided",
    },
    { as: "agent" }
  );

  await serveWithoutDisplayTrees(page);

  await page.goto(`/issues/${issue.key}/decisions`);
  const card = page
    .getByRole("region", { name: "Waiting for your review" })
    .locator("[data-decision]");
  await expect(card.getByRole("heading", { name: LISTED })).toBeVisible();

  // Two blocks below the heading, each drawn once and holding its own text: the doubt in the
  // accented slot, the rest outside it, and the heading line nowhere in the body.
  await expect(card.getByTestId("decision-unsure")).toHaveText("Unsure: the index may be slow.");
  await expect(card.getByText("Notices live in a table.")).toHaveCount(1);
  await expect(card).not.toContainText("##");

  // The Change still has a quote on this path: the first block's own markdown, which is what
  // the browser has when the server sent it no reading to flatten.
  await card.getByRole("button", { name: "Change" }).click();
  await expect(
    page.getByRole("form", { name: `Change ${LISTED}` }).getByTestId("decision-quote")
  ).toHaveText("Notices live in a table.");
});

// SLOW(>=2s): runs the page's clock past the 30 s read bound and the 30 s send deadline, and
// waits out the second a write waits before it is made again once the browser is back online.
// Send change reads the text of the document the decision's block stands in, here the spec, once,
// at the press, to count which of the quote's places is the decision's own, and Send change is off
// while that read is out. The browser is offline at the press, so that read is one TanStack
// pauses and never answers. At the read bound (`REQUEST_DEADLINE_MS`, web/src/api/client.ts) the
// read is given up as a failed one is, and the change goes as the keyed write it is, its anchor
// naming no place; that write keeps trying while the browser is offline, and past its own
// deadline (`SEND_DEADLINE_MS`) the shell offers Stop trying for it, as for every write; back
// online, it lands, anchored where its quote stands, once, in the document, and the form goes.
// The first assertion after the jump past the bound fails where the read holds Send change
// unbounded: no write is out.
test("Send change is let go within the read bound when the decisions document cannot be read offline, and the change goes as a write that keeps trying", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Notices are lost today.\n",
    title: "Decisions read offline",
  });
  const spec = await getArtifact(issue.primary_artifact_id ?? "");
  await editArtifact(
    spec.id,
    {
      ops: [{ after: "end", markdown: decisionsPart("d4", DECISION, REASON), op: "insert" }],
      summary: "decided",
    },
    { as: "agent" }
  );
  const reasonBlock = await blockId(spec.id, REASON);

  await page.clock.install();
  await page.goto(`/issues/${issue.key}/decisions`);
  const waiting = page.getByRole("region", { name: "Waiting for your review" });
  await waiting.getByRole("button", { name: "Change" }).click();
  const composer = page.getByRole("form", { name: `Change ${DECISION}` });
  await expect(composer.getByTestId("decision-quote")).toHaveText(REASON);
  await composer.getByRole("textbox").fill(LISTED_CHANGE);
  const sendChange = composer.getByRole("button", { name: "Send change" });
  const pending = pendingWrites(page);
  try {
    await goOffline(page);
    await sendChange.click();
    // The press reads the spec's text, which the browser cannot send: Send change is off while it
    // waits, and no write is out yet.
    await expect(sendChange).toBeDisabled();
    await expect(pending).toHaveCount(0);

    // The bound is the request deadline from the press (`readWithinBound`), which the page's own
    // clock runs.
    await runPast(page, REQUEST_DEADLINE_MS);
    await expect(pending, "the change did not go as a write past the read bound").toBeVisible();
    await expect(composer).toBeVisible();

    // The write keeps trying with the browser offline, and past its deadline it is late: the
    // shell names it and offers Stop trying for it.
    await runPast(page, SEND_DEADLINE_MS + 1);
    await expect(
      pending
        .getByRole("listitem")
        .filter({ hasText: DECISION })
        .getByRole("button", { exact: true, name: STOP_TRYING_LABEL })
    ).toBeVisible();
  } finally {
    await context.setOffline(false);
  }

  // Back online, the write lands: the form goes, nothing is pending, and the comment is anchored
  // to the block its quote stands in, the one place it does.
  await expect(composer).toBeHidden();
  await expect(pending).toHaveCount(0);
  await expect
    .poll(async () => {
      const comments = await listComments(issue.key, spec.id);
      return comments
        .filter((comment) => comment.body === LISTED_CHANGE)
        .map((comment) => comment.anchor);
    })
    .toMatchObject([{ block_id: reasonBlock, orphaned: false, quote: REASON }]);
});
