/** @stack real uploads, edits, deletes and first-index settlements must reach the mounted page */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import type { DispatchEvent, LiveServerFrame } from "../web/src/api/types";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  editComment,
  getArtifactText,
  getIssue,
  latestVersion,
} from "./api";
import { blockId } from "./editor";
import { nodeRow, openIssue, unfoldEveryBranch } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocket, watchLiveSockets } from "./live-socket-watch";
import { expect, type Locator, type Page, test } from "./test";

// Every row seeds through the real API and reads the real server. Existing blocks are found
// through `blockId`; the first-index rows instead cite a corpus block's authored id before its
// issue exists, so no read can wait for that block to be indexed before the missing state.
//
// These rows need the real stack: uploads, edits, deletes and the first index must reach a page
// that stays open. What the **Referenced by** panel draws over one fixed answer is in
// `block-references.stub.e2e.ts`.

// `editArtifact` writes its version inside the request, so the version read below is true within
// a round trip: the default ladder would not look again until 350 ms.
const PROBE = { intervals: [50, 50, 100, 200, 500] };

// The project every row of this file seeds into. The reset and alice's sign-in are the `test`
// this file imports (e2e/test.ts), so what is left here is the seeding alone.
test.beforeEach(async () => {
  await createProject({ key: "CORE", name: "Core" });
});

/** Opens the hover card of `link` from the keyboard, which every project can do (the phone
 *  project has no hover), and answers the card. */
async function openCard(page: Page, link: Locator): Promise<Locator> {
  await page.keyboard.press("Escape");
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await link.focus();
  const card = page.getByRole("tooltip");
  await expect(card).toBeVisible();
  return card;
}

test("a pinned link keeps the text of the version it pins, says how the block stands since, and opens that version", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro paragraph.\n\nP ships on Friday.\n",
    title: "Pinned block",
  });
  const specId = issue.primary_artifact_id;
  const paragraph = await blockId(specId, "P ships on Friday.");
  const pinned = await latestVersion(specId);
  const slug = ((await getIssue(issue.key)).artifacts ?? []).find(
    (artifact) => artifact.id === specId
  )?.slug;
  expect(slug).toBeDefined();
  const block = `dispatch://${issue.key}/spec#b-${paragraph}`;
  await createComment(issue.key, { body: `Now ${block} and then ${block}@v${pinned}.` });

  await editArtifact(specId, {
    ops: [{ find: "Friday", op: "replace", with: "Monday" }],
    summary: "Move the day",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(pinned + 1);

  await page.goto(`/issues/${issue.key}/conversation`);
  const turns = page.getByRole("list", { name: "Conversation turns" });
  await expect(turns.getByRole("link", { name: "P ships on Monday." })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/spec#b-${paragraph}`
  );
  const old = turns.getByRole("link", { name: "P ships on Friday." });
  await expect(old).toBeVisible();
  const card = await openCard(page, old);
  await expect(card).toContainText(`Version ${pinned}`);
  await expect(card).toContainText(`Changed in version ${pinned + 1}`);
  await expect(card).toContainText("P ships on Friday.");
  await page.keyboard.press("Escape");
  await expect(old).toHaveAttribute("href", `/issues/${issue.key}/artifacts/${slug}?v=${pinned}`);
  await old.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/${slug}?v=${pinned}`);

  await editArtifact(specId, {
    ops: [{ block: paragraph, op: "delete" }],
    summary: "Drop the day",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(pinned + 2);
  await page.goto(`/issues/${issue.key}/conversation`);
  const removed = page
    .getByRole("list", { name: "Conversation turns" })
    .getByRole("link", { name: "P ships on Friday." });
  await expect(removed).toBeVisible();
  const removedCard = await openCard(page, removed);
  await expect(removedCard).toContainText(`Removed in version ${pinned + 2}`);
  await expect(removedCard).toContainText("P ships on Friday.");
});

test("a block reference a person made keeps resolving after an upload that leaves its block alone", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec:
      "The retry policy is this issue's subject.\n\n" +
      "The retry cap holds at three attempts.\n\n" +
      "The rollout waits on review.\n",
    title: "Uploaded spec",
  });
  const specId = issue.primary_artifact_id;
  const cited = "The retry cap holds at three attempts.";
  const citedId = await blockId(specId, cited);
  const spec = ((await getIssue(issue.key)).artifacts ?? []).find(
    (artifact) => artifact.id === specId
  );
  if (spec === undefined) {
    throw new Error(`${issue.key} has no primary document`);
  }
  await createComment(issue.key, {
    body: `We cap it per dispatch://${issue.key}/spec#b-${citedId}.`,
  });
  const before = await latestVersion(specId);

  // A whole document posted under the document's own name is a new version of it through
  // `docs.ReplaceText`, the path `dispatch artifact` takes. This one holds the document's own
  // text with one other paragraph changed, so the cited paragraph is left exactly as it was.
  const { markdown, token } = await getArtifactText(specId);
  const uploaded = markdown.replace(
    "The rollout waits on review.",
    "The rollout waits on the staging run."
  );
  expect(uploaded).not.toBe(markdown);
  expect(uploaded).toContain(cited);
  // The upload replaces the whole document, so it names the token of the version it replaces: the token this same
  // read answered.
  if (token === undefined) {
    throw new Error(`${spec.name} answers no document token`);
  }
  await createIssueArtifact(issue.key, {
    content: uploaded,
    name: spec.name,
    precondition: { document: token },
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(before + 1);

  // The reference still names a block of the live document, so it reads that paragraph's text and
  // opens the document at it.
  await page.goto(`/issues/${issue.key}/conversation`);
  const link = page
    .getByRole("list", { name: "Conversation turns" })
    .getByRole("link", { name: cited });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${citedId}`);
  // The id the comment names is still the id `GET /api/v1/artifacts/{id}/blocks` gives that
  // paragraph, not one the upload re-minted.
  expect(await blockId(specId, cited)).toBe(citedId);

  await link.click();
  await expect(page).toHaveURL(`/issues/${issue.key}/spec#b-${citedId}`);
  await expect(page.getByRole("textbox", { name: "Document editor" })).toContainText(cited);
});

// A link to a block of a comment reads the block's graph read, which is fetched again only by an
// event that can change it (`blockQuery`, staleTime Infinity). The comment's own edit is one: the
// open card shows the reworded paragraph with no reload. The link itself reads as the block's
// citation, its issue's key, its kind and the comment's author, which the edit leaves as it is.
test("a link to a block of a comment shows the block's new text once its author edits it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Comment block text" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta as first written." });
  await createComment(issue.key, {
    body: `The detail is in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

  // The first events subscription resumes from the sign-in check's head, so once the live socket
  // opens, every write after this reaches the page. The card's refetch for such an event is held
  // to one per second (`MIN_REFETCH_INTERVAL_MS`): a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const citation = `${issue.key} · block of a comment by alice`;
  const link = turns.getByRole("link", { name: citation });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/comments/${cited.id}#b-b2`);
  const card = await openCard(page, link);
  await expect(card).toContainText("Comment · alice");
  await expect(card).toContainText("Beta as first written.");

  // The author rewords the cited paragraph; b1 stays, so the reworded paragraph keeps b2.
  await editComment(cited.id, { body: "Alpha first.\n\nBeta as reworded." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).toContainText("Beta as reworded.", { timeout: 5_000 });
  await expect(card).not.toContainText("as first written");
  await expect(turns.getByRole("link", { name: citation })).toHaveAttribute(
    "href",
    `/issues/${issue.key}/comments/${cited.id}#b-b2`
  );
  await expect(turns).not.toContainText("as first written");
});

// The author's edit that deletes the cited paragraph is an edit too: the open card stops showing
// the paragraph's text without a reload, and the link reads as a freshly loaded page reads the
// same link: no text of a paragraph the comment no longer holds, and no citation of a block
// Dispatch answers is gone, but the words its writer wrote, with no link (R8).
test("a link to a block of a comment stops showing the block's text once its author deletes it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "Deleted comment block" });
  const cited = await createComment(issue.key, { body: "Alpha first.\n\nBeta soon deleted." });
  await createComment(issue.key, {
    body: `The detail was in dispatch://${issue.key}/comment/${cited.id}#b-b2 today.`,
  });

  // The card's refetch for a live event is held to one per second (`MIN_REFETCH_INTERVAL_MS`):
  // a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const citation = `${issue.key} · block of a comment by alice`;
  const link = turns.getByRole("link", { name: citation });
  const card = await openCard(page, link);
  await expect(card).toContainText("Beta soon deleted.");

  await editComment(cited.id, { body: "Alpha first." });
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).not.toContainText("Beta soon deleted.", { timeout: 5_000 });
  await expect(turns.getByRole("link", { name: citation })).toHaveCount(0);
  await expect(turns).toContainText(`dispatch://${issue.key}/comment/${cited.id}#b-b2`);
});

// A link to a block of a document reads the same block read, which a version of the document
// fetches again: a document edit that deletes the cited block makes it answer 404, and the open
// card and the link stop showing the block's text without a reload, reading as a freshly loaded
// page reads the same link (no text of a block the document no longer holds). The reference then
// reads the address its author wrote, with no link: the reference rule, which replaces the link
// an earlier rule kept, says "A reference whose target Dispatch cannot resolve … reads as a named
// state rather than an error: the words the writer wrote, with no link." The hover card the
// reader opened before the delete is not the reference's own words: it heads with the route's
// short form, as it does for every target it has not read yet.
// SLOW(>=2s): the second load is the claim - a freshly loaded page reads the same link the same
// way - so this row pays two document loads.
test("a link to a block of a spec stops showing the block's text once a document edit deletes it, with no reload", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro paragraph.\n\nGamma soon deleted.\n",
    title: "Deleted spec block",
  });
  const specId = issue.primary_artifact_id;
  const paragraph = await blockId(specId, "Gamma soon deleted.");
  const before = await latestVersion(specId);
  await createComment(issue.key, {
    body: `The detail was in dispatch://${issue.key}/spec#b-${paragraph} today.`,
  });

  // The card's refetch for a live event is held to one per second (`MIN_REFETCH_INTERVAL_MS`):
  // a page timer the page's own clock fires.
  const stream = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/conversation`);
  await stream;
  const turns = page.getByRole("list", { name: "Conversation turns" });
  const link = turns.getByRole("link", { name: "Gamma soon deleted." });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/spec#b-${paragraph}`);
  const card = await openCard(page, link);
  await expect(card).toContainText("Gamma soon deleted.");

  await editArtifact(specId, {
    ops: [{ block: paragraph, op: "delete" }],
    summary: "Drop the paragraph",
  });
  await expect.poll(() => latestVersion(specId), PROBE).toBe(before + 1);
  await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(card).not.toContainText("Gamma soon deleted.", { timeout: 5_000 });
  await expect(card).toHaveText(`${issue.key} spec block`);
  await expect(turns.getByRole("link", { name: "Gamma soon deleted." })).toHaveCount(0);
  const written = `dispatch://${issue.key}/spec#b-${paragraph}`;
  const turn = turns.locator(":scope > li").filter({ hasText: "The detail was in" });
  await expect(turn).toContainText(`The detail was in ${written} today.`);
  await expect(turns.getByRole("link", { exact: true, name: written })).toHaveCount(0);

  // A freshly loaded page reads the same reference the same way.
  await page.reload();
  const fresh = page.getByRole("list", { name: "Conversation turns" });
  await expect(fresh.locator(":scope > li").filter({ hasText: "The detail was in" })).toContainText(
    `The detail was in ${written} today.`
  );
  await expect(fresh.getByRole("link", { exact: true, name: written })).toHaveCount(0);
  await expect(fresh.getByRole("link", { name: "Gamma soon deleted." })).toHaveCount(0);
});

for (const { outline, title } of [
  {
    outline: false,
    title:
      "a missing spec block's graph 404 becomes a named Conversation link after its first index, with no reload",
  },
  {
    outline: true,
    title:
      "a missing spec block's gone names become a named outline chip after its first index, with no reload",
  },
]) {
  // SLOW(>=2s): an actual missing response precedes the create, then the page waits for the
  // block-index reconciliation's first index of the new spec, up to its 30 s idle interval plus
  // the pass itself, and the event scheduler's refetch of that same cache entry.
  test(title, async ({ page }, testInfo) => {
    const host = await createIssue({
      project: "CORE",
      spec: "The host keeps the citation mounted.\n",
      title: "Future block citation",
    });
    expect(host.key).toBe("CORE-1");
    // The host's spec is within the inline bound, so its create indexes it in its own transaction
    // and appends no `artifact.references_indexed`: no later index of the host can refresh the
    // outline's batch after the target is created and rescue the negative control.
    const targetKey = "CORE-2";
    const block = "callout-1";
    // Until its spec's first index, the outline's one names read answers the block 200 with
    // `gone: true`, and the legacy Conversation's graph read of it answers 404. The settlement
    // names the block in `references_changed` under its canonical address (`refs.BlockRef`),
    // and another rule reads again a graph read opened on exactly an address the payload names
    // (`changedReferenceTargets`). So the Conversation cites the block under the spec's slug,
    // the other address of the same block (`text.TargetID`), whose 404 only the settlement's own
    // rule reads again (`appendDocumentPanel`). Only the settlement's own case of
    // `referenceNameTargets` reads a names read again on this event, whatever the payload names,
    // so the outline cites the canonical address.
    const address = outline
      ? `dispatch://${targetKey}/spec#b-${block}`
      : `dispatch://${targetKey}/artifact/spec#b-${block}`;
    const href = outline
      ? `/issues/${targetKey}/spec#b-${block}`
      : `/issues/${targetKey}/artifacts/spec#b-${block}`;
    const citation = await createComment(host.key, { body: `The future block is ${address}.` });
    if (outline) await withIssuePage(page.context(), "alice");

    const live = watchLiveSockets(page);
    const indexed: Extract<DispatchEvent, { type: "artifact.references_indexed" }>[] = [];
    page.on("websocket", (socket) => {
      if (!isLiveSocket(socket)) return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as LiveServerFrame;
        if (frame.type === "event" && frame.event.type === "artifact.references_indexed") {
          indexed.push(frame.event);
        }
      });
    });
    const missingRead = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return outline
        ? url.pathname === "/api/v1/reference-targets" &&
            url.searchParams.getAll("ref").includes(address)
        : url.pathname === "/api/v1/references" && url.searchParams.get("to") === address;
    });
    const path = `/issues/${host.key}/conversation`;
    if (outline) {
      // The new page opens at `/issues/<key>` on its Dashboard, which draws no tree. Its
      // conversation view draws the comment's row, and the page's opening puts the focus on a
      // row once every read of the tree has answered (`openIssue`).
      await openIssue(page, host.key);
    } else {
      await page.goto(path);
    }
    // The same events_start barrier as openLive in refresh-freshness.e2e.ts: every write after
    // this reaches the mounted page's feed, not just a socket whose handshake completed.
    await expect.poll(() => live.received.includes("events_start")).toBe(true);
    const missing = await missingRead;
    const missingBody: unknown = await missing.json();
    expect(missing.status()).toBe(outline ? 200 : 404);
    if (outline) {
      expect(missingBody).toMatchObject({
        targets: expect.arrayContaining([expect.objectContaining({ gone: true, ref: address })]),
      });
    }
    await testInfo.attach("missing-cache-answer", {
      body: JSON.stringify(
        { body: missingBody, status: missing.status(), url: missing.url() },
        null,
        2
      ),
      contentType: "application/json",
    });

    if (outline) {
      // The outline folds to its frontier, so the comment's row may stand in a shut branch: open
      // every one, as part G's rows do.
      await unfoldEveryBranch(page);
    }
    const row = outline
      ? nodeRow(page, citation.id).first()
      : page
          .getByRole("list", { name: "Conversation turns" })
          .locator(":scope > li")
          .filter({ hasText: "The future block is" });
    await expect(row).toBeVisible();
    if (outline) {
      // The outline keeps an unresolved address as written in its row chip. Unlike the legacy
      // reference, it already has an href; the missing name, not that href, must change here.
      await expect(row.locator(`a[data-row-reference="${address}"]`).first()).toHaveText(address);
    } else {
      await expect(row.locator(`[data-dispatch-missing="${address}"]`).first()).toHaveText(address);
      await expect(row.locator(`[data-dispatch-ref="${address}"]`)).toHaveCount(0);
      await expect(row.getByRole("link", { exact: true, name: address })).toHaveCount(0);
    }
    // The handle is taken once on purpose, of the row the waits above found drawn: it names that
    // element, which the row checks after the first index is still the one connected.
    const mounted = await row.elementHandle();
    expect(mounted).not.toBeNull();
    await testInfo.attach("before-first-index", {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    // The page the transition must happen on, with no navigation and no reload.
    const opened = page.url();
    expect(new URL(opened).pathname).toBe(path);

    // The corpus supplies an authored stable id in the very first spec; blockId() would wait
    // for indexing and destroy the pre-create missing state this row needs. The plain 2,000-item
    // list after it renders 2,001 blocks (`api/block_index_deferral_test.go`), past the 2,000 a
    // version write indexes in its own request (`deferBlockIndexBlocks`,
    // `docs/reference_excerpts.go`), so the create leaves the spec's blocks owed, and the
    // block-index reconciliation's first index of them appends the event the page must act on
    // (`indexOwedDocument`, `docs/block_index.go`). The list's items hold no reference.
    const target = await createIssue({
      project: "CORE",
      spec: `${fixture("callout").markdown}\n\n${"- x\n".repeat(2_000)}`,
      title: "First indexed block",
    });
    expect(target.key).toBe(targetKey);
    // On an idle server the reconciliation waits 30 s between passes
    // (`BlockIndexReconcileInterval`, `docs/block_index.go`), so the event can come that interval
    // after the create; the poll waits for it and 15 s more for the pass itself, inside the row's
    // 60 s.
    await expect
      .poll(
        () => indexed.find((event) => event.payload.artifact_id === target.primary_artifact_id),
        { timeout: 45_000 }
      )
      .toMatchObject({
        issue_key: targetKey,
        payload: { artifact_id: target.primary_artifact_id },
        type: "artifact.references_indexed",
      });
    const settlement = indexed.find(
      (event) => event.payload.artifact_id === target.primary_artifact_id
    );
    await testInfo.attach("first-index-settlement", {
      body: JSON.stringify(settlement, null, 2),
      contentType: "application/json",
    });
    expect(settlement?.artifact_id ?? null).toBeNull();
    if (!outline) {
      // Two other rules read a graph read again: one opened on an address a `references_changed`
      // entry names, and every one when the payload lists a truncated kind this page does not
      // know (`changedReferenceTargets`, `EVERY_REFERENCE_READ`). Either would rescue the 404
      // without the settlement's own rule, so the payload may hold neither.
      expect(
        (settlement?.payload.references_changed ?? []).filter((changed) => changed.ref === address)
      ).toEqual([]);
      expect(settlement?.payload.references_changed_truncated ?? false).toBe(false);
      expect(settlement?.payload.references_changed_truncated_kinds ?? []).toEqual([]);
    }

    try {
      const named = outline
        ? row.locator(`a[data-row-chip][data-row-reference="${address}"]`).first()
        : row.getByRole("link", { name: "Body text." });
      await expect(named, "the mounted citation must take the indexed block's words").toHaveText(
        "Body text."
      );
      await expect(named).toHaveAttribute("href", href);
      await expect(row).not.toContainText(address);
      expect(await mounted?.evaluate((element) => element.isConnected)).toBe(true);
      await expect(page).toHaveURL(opened);
    } finally {
      // Kept on a failing negative control too: the raw address still on the same page is the
      // expected failure, not a setup error, a missed settlement or a different timeout.
      await testInfo.attach("after-first-index", {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    }
  });
}
