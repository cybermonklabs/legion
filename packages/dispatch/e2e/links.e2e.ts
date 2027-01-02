/** @stack real issue references, document versions, approval requests and comments */
import { REF_PREVIEW_CARD_ID } from "../web/src/lib/ref-preview-card";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  editArtifact,
  getIssueArtifactText,
  requestApproval,
  withOpenedAsk,
} from "./api";
import {
  documentEditor,
  installEditorHandles,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { expectTimeout } from "./expect-timeout";
import { inboxPane, paneScroller, selectRow } from "./inbox-pane";
import { readsLinkedDocument } from "./linked-records";
import { type BrowserContext, expect, type Locator, type Page, type Request, test } from "./test";
import { withAlice } from "./users";

const WIDE = { height: 900, width: 1440 };

declare global {
  interface Window {
    __dispatchDocumentMark?: boolean;
  }
}

/** The session that asks every question these seeds write, and edits every document. */
const asker = {
  actor: { id: "e2e-document-links", kind: "session" as const },
  as: "agent" as const,
};

// ---------------------------------------------------------------------------
// A page opened in a new tab, and a move that loads no new document.
// ---------------------------------------------------------------------------

/** The other site the rows' web links point to (`https://example.com/a`). Each context serves
 *  it itself (`newPageAt`), so no row reaches the network. */
const OTHER_SITE = "https://example.com";

/** The contexts that already serve `OTHER_SITE`, so a second `newPageAt` in one context adds no
 *  second route over the first. */
const servingOtherSite = new WeakSet<BrowserContext>();

/**
 * The page `act` opens in `context`, read from the context's `page` event, which fires for every
 * new page of the context however the page under test opened it: `window.open` with
 * `noopener`, a modifier click, a middle click. The page is answered once its document has
 * loaded, at the address it was opened at. Every `OTHER_SITE` address answers a page of its own
 * from the context's route.
 *
 * Each wait ends at `expectTimeout`, the bound the rows' own assertions wait for a state, with a
 * failure that names `what` - the press the row made - and the wait that ran out, where the
 * context's own deadline would end it later with no word of what was awaited.
 */
async function newPageAt(
  context: BrowserContext,
  act: () => Promise<unknown>,
  what: string
): Promise<Page> {
  if (!servingOtherSite.has(context)) {
    servingOtherSite.add(context);
    await context.route(`${OTHER_SITE}/**`, (route) =>
      route.fulfill({
        body: "<!doctype html><title>Another site</title><p>Another site.</p>",
        contentType: "text/html",
      })
    );
  }
  // Awaited together, so a press that throws ends the wait with it rather than leaving the wait
  // to fail on its own later.
  const [page] = await Promise.all([
    context.waitForEvent("page", { timeout: expectTimeout }).catch((error: unknown) => {
      throw new Error(`${what}: no new page opened within ${expectTimeout} ms`, { cause: error });
    }),
    act(),
  ]);
  await page
    .waitForURL((url) => url.href !== "about:blank", {
      timeout: expectTimeout,
      waitUntil: "domcontentloaded",
    })
    .catch((error: unknown) => {
      throw new Error(
        `${what}: the new page at ${page.url()} did not load its document within ${expectTimeout} ms`,
        { cause: error }
      );
    });
  if (new URL(page.url()).origin === OTHER_SITE) {
    expect(
      await page.evaluate(() => window.opener === null),
      `${what}: the tab has no opener`
    ).toBe(true);
  }
  return page;
}

/** Marks the document `page` shows, on its `window`: a move inside the app keeps the mark, and
 *  a load of a new document, a reload included, replaces `window` and the mark with it. */
async function markDocument(page: Page): Promise<void> {
  await page.evaluate(() => {
    window.__dispatchDocumentMark = true;
  });
}

/** Whether `page` loaded a new document since `markDocument` marked the one it showed. */
async function reloaded(page: Page): Promise<boolean> {
  return page.evaluate(() => window.__dispatchDocumentMark !== true);
}

/** The other site every web link below points to, which `newPageAt` serves. */
const AWAY = `${OTHER_SITE}/a`;
/** The other site the link inside the spec's commented text points to. */
const COMMENTED_AWAY = `${OTHER_SITE}/b`;

/** The issue the links name, and the issue whose spec holds them. */
interface LinkSeed {
  readonly other: { readonly key: string; readonly title: string };
  readonly issueKey: string;
  /** The comment on the issue that holds the first three links, on its Conversation tab. */
  readonly commentId: string;
  /** The approval request of the spec, which the Inbox's reading pane draws as the spec. */
  readonly approvalAskId: string;
}

/** The seeds of k-link-click and k-link-keys: an open issue whose spec holds a link to another
 *  site, a `dispatch://` link to another issue, that issue's bare key, its address as a link
 *  whose text is the address (whose title the editor draws beside a link it hides), and a web
 *  link inside text a comment is anchored to; a comment on the issue holding the first three
 *  links; a later version of the spec, so its version 1 is a past version; and an approval
 *  request of the spec. */
async function seedLinkSpec(): Promise<LinkSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const title = "Ledger handover";
  const other = await createIssue({ project: "CORE", title });
  const issue = await createIssue({
    project: "CORE",
    spec: [
      "# Mirror replay",
      "",
      `Read [a page elsewhere](${AWAY}) first.`,
      "",
      `See [the other issue](dispatch://${other.key}) for the handover.`,
      "",
      `The bare key ${other.key} names it too.`,
      "",
      `Its address <dispatch://${other.key}> reads as its title.`,
      "",
      `A reviewer asked about [the commented page](${COMMENTED_AWAY}) here.`,
      "",
    ].join("\n"),
    title: "Mirror replay",
  });
  await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "the commented page" },
    body: "Is this the right page?",
  });
  const comment = await createComment(issue.key, {
    body: `Read [a page elsewhere](${AWAY}), see [the other issue](dispatch://${other.key}) and ${other.key}.`,
  });
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: "A later line.", op: "insert" }] },
    asker
  );
  const approval = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The replay draft." }, asker)
  );
  return {
    approvalAskId: approval.ask.id,
    commentId: comment.id,
    issueKey: issue.key,
    other: { key: other.key, title },
  };
}

/** The four places a reader reads the spec's links in: the issue's Spec view, which the reader
 *  edits, version 1 of it, the Inbox's reading pane on the approval request of it, and the
 *  comment on the issue's Conversation tab. */
type LinkView = "the editable spec" | "the past version" | "the reading pane" | "the comment";

/** The three links of a view: the web link, the `dispatch://` link, and the title drawn for the
 *  bare key (in the comment, the reference link the body draws for it). */
interface ViewLinks {
  readonly scope: Locator;
  readonly away: Locator;
  readonly issue: Locator;
  readonly key: Locator;
}

/** Opens `view` at 1440x900 and answers its links, once the key's title is drawn. */
async function openLinkView(page: Page, seed: LinkSeed, view: LinkView): Promise<ViewLinks> {
  await page.setViewportSize(WIDE);
  let scope: Locator;
  if (view === "the editable spec") {
    await openSpec(page, seed.issueKey, "here.");
    scope = documentEditor(page);
  } else if (view === "the past version") {
    await page.goto(`/issues/${seed.issueKey}/artifacts/spec?v=1`);
    scope = page
      .getByRole("region", { name: "Document version 1" })
      .getByRole("textbox", { name: "Document editor" });
  } else if (view === "the reading pane") {
    await page.goto("/?assignee=everyone");
    await selectRow(page, seed.approvalAskId);
    scope = inboxPane(page).getByRole("textbox", { name: "Document editor" });
  } else {
    await page.goto(`/issues/${seed.issueKey}/conversation`);
    scope = page.locator(`[data-turn="comment:${seed.commentId}"]`);
  }
  const reference = `dispatch://${seed.other.key}`;
  const links: ViewLinks =
    view === "the comment"
      ? {
          away: scope.getByRole("link", { exact: true, name: "a page elsewhere" }),
          issue: scope.locator(`a[data-dispatch-ref="${reference}"]`).nth(0),
          key: scope.locator(`a[data-dispatch-ref="${reference}"]`).nth(1),
          scope,
        }
      : {
          away: scope.getByRole("link", { exact: true, name: "a page elsewhere" }),
          issue: scope.getByRole("link", { exact: true, name: "the other issue" }),
          // The bare key's own title, in its own paragraph: the address link of the next
          // paragraph draws the same reference's title and can draw it first, so a wait for the
          // first title anywhere let a row reach for the bare key's before the editor had drawn
          // it (CI run 44535117619, whose page shows the bare key as plain text).
          key: scope
            .locator("p", { hasText: "The bare key" })
            .locator(`a.dispatch-reference[data-dispatch-href="${reference}"]`),
          scope,
        };
  await expect(links.away, `${view} draws the web link`).toBeVisible();
  await expect(links.key, `${view} draws the key's title`).toHaveAccessibleName(
    new RegExp(seed.other.title)
  );
  // The pointer stays where the last step left it, which a new page can draw a link under: the
  // key's title, say, which a row clicks and then opens the view again. Resting there, it opens
  // that link's hover card (`RefPreview.tsx`), and the card covers the line below it, so a click
  // the row makes next lands on the card - Firefox measured it, 2 of 4 runs of the first row
  // below in the tester's pod (test handoff v14). The pointer goes to the page's corner, on no
  // link, and the row waits out the card's close.
  await page.mouse.move(1, 1);
  await expect(
    page.locator(`#${REF_PREVIEW_CARD_ID}`),
    `${view} shows no hover card once the pointer has left its links`
  ).toBeHidden();
  return links;
}

/**
 * Runs `open`, which opens a new page of `page`'s context and answers it, or `undefined` when it
 * opened none, and hands what it answered to `read`; then closes that page and waits until
 * `page`'s window has the size it had before `open` ran. Answers what `read` answers. Every row
 * here that closes a new page and goes on with the first page closes it here, and the size is
 * read here, before `open`, so no row can leave it unread.
 *
 * Firefox under Playwright gives the first page's window the closed page's size and keeps it:
 * 1280x806 outside, where it was 1440x986, the page still reading 1440x900 inside. A press then
 * lands away from its aim. A click near the bottom of the viewport reached no element of the
 * page (builds Jobs `infra-2160-probe-how-qp655` and `infra-2160-probe-low-8858d`, 2026-11-23).
 * A press aimed past x 1280, as at the spec margin's card, is outside the window: the page moves
 * 160 px left in the window as the press reaches it, and the press's first events can land where
 * the page stood before it moved. A click aimed at the margin card's `dispatch://` link at
 * x 1316 went down at 1156, on the web link beside it, and came up at 1316, the page's left edge
 * on the screen going from x 4 to -156 between the two, so the click went to the card's preview,
 * which unfolded the card and opened no link (builds Job `infra-2160-ffl-probe2-click-4dvtv`,
 * 2026-11-24). That is the harness's window around its emulated viewport: a person's press
 * reaches the page where their pointer is. Setting the viewport again sizes the window to the
 * page again, and the wait holds until the window has the size it had before `open`, since the
 * window can take it after `setViewportSize` has answered (18 of 82 reads straight after it
 * still found 1280x806, builds Job `infra-2160-ffl-probe3-click-cxzpd`).
 */
async function withNewPage<Opened extends Page | undefined, T>(
  page: Page,
  open: () => Promise<Opened>,
  read: (opened: Opened) => T | Promise<T>
): Promise<T> {
  const size = await page.evaluate(() => [window.outerWidth, window.outerHeight] as const);
  const opened = await open();
  const answer = await read(opened);
  if (opened === undefined) return answer;
  await opened.close();
  await page.setViewportSize(page.viewportSize() ?? WIDE);
  await page.waitForFunction(
    ([width, height]) => window.outerWidth === width && window.outerHeight === height,
    size
  );
  return answer;
}

/** What `act` opens in a new page of `page`'s context, whose address it answers once loaded; the
 *  page is closed (`withNewPage`). A press that opens no page fails by `what`, the press's own
 *  words (`newPageAt`). */
async function openedAddress(
  page: Page,
  act: () => Promise<unknown>,
  what: string
): Promise<string> {
  return withNewPage(
    page,
    () => newPageAt(page.context(), act, what),
    (opened) => opened.url()
  );
}

/** Whether `page` shows the other issue's page, reached with no new load of the application. */
async function expectInApp(page: Page, seed: LinkSeed, what: string): Promise<void> {
  await expect(page, `${what} moves the page to ${seed.other.key}`).toHaveURL(
    new RegExp(`/issues/${seed.other.key}(/|$)`)
  );
  expect(await reloaded(page), `${what} loads no new document`).toBe(false);
}

/** The spec's stored Markdown, as the server holds it. */
async function storedSpec(seed: LinkSeed): Promise<string> {
  return (await getIssueArtifactText(seed.issueKey, "spec")).markdown;
}

/** A plain primary click on each of `view`'s three links: the web link opens a new page at the
 *  other site and the Dispatch page stays where it was; the `dispatch://` link and the key move
 *  the same page to the other issue, with no new load of the application. */
async function clickEachLink(page: Page, seed: LinkSeed, view: LinkView): Promise<void> {
  let links = await openLinkView(page, seed, view);
  const at = page.url();
  expect(
    await openedAddress(
      page,
      () => links.away.click(),
      `k-link-click: in ${view}, a click on the web link`
    ),
    `k-link-click: in ${view}, a click on the web link opens a new page at ${AWAY}`
  ).toBe(AWAY);
  expect(page.url(), `k-link-click: in ${view}, the Dispatch page stays at its address`).toBe(at);

  await markDocument(page);
  await links.issue.click();
  await expectInApp(page, seed, `k-link-click: in ${view}, a click on the dispatch:// link`);

  links = await openLinkView(page, seed, view);
  await markDocument(page);
  await links.key.click();
  await expectInApp(page, seed, `k-link-click: in ${view}, a click on the key's title`);
}

// SLOW(>=2s): the spec opened four times, two new pages loaded, and four new tabs of Dispatch.
// @firefox: the click each engine sends on a link, whose fields decide the path the link opens
// through (Firefox sends Enter's click on a focused link with `detail` 1, Chromium with 0).
test("k-link-click: in the spec the reader edits, a plain click opens each link, a pointer over one shows no Open link card, and Ctrl and a middle click open a new tab @firefox", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  await clickEachLink(page, seed, "the editable spec");

  // The web link inside the text a comment is anchored to opens too, rather than the comment.
  await openLinkView(page, seed, "the editable spec");
  const commented = documentEditor(page).getByRole("link", {
    exact: true,
    name: "the commented page",
  });
  expect(
    await openedAddress(
      page,
      () => commented.click(),
      "k-link-click: in the editable spec, a click on the link inside commented text"
    ),
    `k-link-click: in the editable spec, a click on the link inside commented text opens ${COMMENTED_AWAY}`
  ).toBe(COMMENTED_AWAY);

  const links = await openLinkView(page, seed, "the editable spec");
  await links.away.hover();
  // The Open link card showed as the pointer rested on a link, so the pointer rests the
  // half second the check names before the row looks for the card.
  await page.waitForTimeout(500);
  const cards = await page
    .getByText("Open link", { exact: true })
    .evaluateAll((nodes) => nodes.filter((node) => (node as HTMLElement).checkVisibility()).length);
  expect(cards, "k-link-click: a pointer over the web link shows no Open link card").toBe(0);

  // Headless Chromium has no primary selection, so a middle click pastes nothing here whether or
  // not the editor prevents its press and release: that part of the check is held by the
  // editor's own unit test, "a middle button's press and release on a link are prevented, so the
  // browser pastes nothing" (packages/proof-editor/tests/dispatch-link-open.test.ts). The row
  // reads that the Markdown is the same after the middle clicks all the same.
  const before = await storedSpec(seed);
  const otherPage = new URL(`/issues/${seed.other.key}`, page.url()).href;
  for (const [link, what] of [
    [links.issue, "the dispatch:// link"],
    [links.key, "the key's title"],
  ] as const) {
    expect(
      await openedAddress(
        page,
        () => link.click({ modifiers: ["ControlOrMeta"] }),
        `k-link-click: a Ctrl+click on ${what}`
      ),
      `k-link-click: a Ctrl+click on ${what} opens a new page at the other issue`
    ).toMatch(new RegExp(`^${otherPage}(/|$)`));
    expect(
      await openedAddress(
        page,
        () => link.click({ button: "middle" }),
        `k-link-click: a middle click on ${what}`
      ),
      `k-link-click: a middle click on ${what} opens a new page at the other issue`
    ).toMatch(new RegExp(`^${otherPage}(/|$)`));
  }
  expect(
    page.url(),
    "k-link-click: the spec stays open through the Ctrl and middle clicks"
  ).toContain(`/issues/${seed.issueKey}/spec`);
  expect(
    await storedSpec(seed),
    "k-link-click: the middle clicks leave the spec's Markdown as it was"
  ).toBe(before);
});

// SLOW(>=2s): the spec and a project document each opened once, a new tab loaded by a Ctrl+click
// in each, and one move in place from each.
// @firefox: the click each engine sends on a link (the row above says why).
test("k-link-click: in the spec the reader edits and in a project document, a plain click on a link opens it after a Ctrl+click on that link opened it in a new tab @firefox", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  const runbook = await createProjectDocument("CORE", {
    content: `# Replay runbook\n\nSee [the other issue](dispatch://${seed.other.key}) for the handover.\n`,
    name: "replay-runbook.md",
  });
  await page.setViewportSize(WIDE);
  for (const [view, path] of [
    ["the editable spec", `/issues/${seed.issueKey}/spec`],
    ["the project document", `/projects/CORE/documents/${runbook.artifact.slug}`],
  ] as const) {
    const step = (text: string) => `k-link-click: in ${view}, ${text}`;
    await page.goto(path);
    await expect(page.getByRole("status", { name: "connected" })).toHaveText("connected");
    const link = documentEditor(page).getByRole("link", { exact: true, name: "the other issue" });
    await expect(link, step("the document draws the dispatch:// link")).toBeVisible();
    // A Ctrl+click opens the link in a new tab; the editor may select around the link as it does.
    expect(
      await openedAddress(
        page,
        () => link.click({ modifiers: ["ControlOrMeta"] }),
        step("a Ctrl+click on the dispatch:// link")
      ),
      step("a Ctrl+click on the dispatch:// link opens a new page at the other issue")
    ).toMatch(new RegExp(`/issues/${seed.other.key}(/|$)`));
    // R1: a primary click with no modifier key on a link opens it, whatever the reader pressed
    // before.
    await markDocument(page);
    await link.click();
    await expect(
      page,
      step("a plain click on the link after the Ctrl+click moves the page to the other issue")
    ).toHaveURL(new RegExp(`/issues/${seed.other.key}(/|$)`));
    expect(await reloaded(page), step("the plain click loads no new document")).toBe(false);
  }
});

// SLOW(>=2s): the spec and a project document each opened once, a text selected in each and one
// move in place from each.
// @firefox: the click each engine sends on a link (k-link-click's first row says why).
test("k-link-click: in the spec the reader edits and in a project document, one plain click on a link inside text the reader selected opens it @firefox", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  const runbook = await createProjectDocument("CORE", {
    content: `# Replay runbook\n\nSee [the other issue](dispatch://${seed.other.key}) for the handover.\n`,
    name: "replay-runbook.md",
  });
  await page.setViewportSize(WIDE);
  for (const [view, path] of [
    ["the editable spec", `/issues/${seed.issueKey}/spec`],
    ["the project document", `/projects/CORE/documents/${runbook.artifact.slug}`],
  ] as const) {
    const step = (text: string) => `k-link-click: in ${view}, ${text}`;
    await page.goto(path);
    await expect(page.getByRole("status", { name: "connected" })).toHaveText("connected");
    const link = documentEditor(page).getByRole("link", { exact: true, name: "the other issue" });
    await expect(link, step("the document draws the dispatch:// link")).toBeVisible();
    // The reader selects the sentence the link stands in, as to comment on it, and then clicks
    // the link: a press and a release on the link, with no drag between them.
    await selectEditorText(page, "the other issue for the handover");
    expect(
      await page.evaluate(() => document.getSelection()?.isCollapsed),
      step("the sentence is selected")
    ).toBe(false);
    // R1: a primary click with no modifier key on a link opens it.
    await markDocument(page);
    await link.click();
    await expect(
      page,
      step("one plain click on the link inside the selected text moves the page to the other issue")
    ).toHaveURL(new RegExp(`/issues/${seed.other.key}(/|$)`));
    expect(await reloaded(page), step("the plain click loads no new document")).toBe(false);
  }
});

// SLOW(>=2s): the spec and a past version each opened once on a phone, and one move in place from
// each.
// @phone-only: a tap is a phone's primary click. Chromium sends a tap's click after its mouseup to
// the anchor the tap landed on, even once the page has moved away from it, and the anchor then
// follows its own `href`.
test("k-link-click: on a phone, a tap on a dispatch:// link in the spec the reader edits and in a past version moves the page to the other issue with no new load of the application @phone-only", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  for (const [view, path] of [
    ["the editable spec", `/issues/${seed.issueKey}/spec`],
    ["the past version", `/issues/${seed.issueKey}/artifacts/spec?v=1`],
  ] as const) {
    const step = (text: string) => `k-link-click: on a phone, in ${view}, ${text}`;
    await page.goto(path);
    if (view === "the past version") {
      const editor = documentEditor(page);
      const away = editor.getByRole("link", { exact: true, name: "a page elsewhere" });
      const at = page.url();
      expect(await openedAddress(page, () => away.tap(), step("a tap on the web link"))).toBe(AWAY);
      expect(page.url(), step("the web link leaves the document in place")).toBe(at);
    }
    const link = page
      .getByRole("textbox", { name: "Document editor" })
      .getByRole("link", { exact: true, name: "the other issue" })
      .first();
    await expect(link, step("the document draws the dispatch:// link")).toBeVisible();
    // Every load of a new document in the page from the tap on: the page's own move to the other
    // issue loads none.
    const loads: string[] = [];
    const onRequest = (request: Request) => {
      if (request.resourceType() === "document" && request.frame() === page.mainFrame()) {
        loads.push(new URL(request.url()).pathname);
      }
    };
    page.on("request", onRequest);
    await markDocument(page);
    await link.tap();
    await expect(page, step("a tap on the link moves the page to the other issue")).toHaveURL(
      new RegExp(`/issues/${seed.other.key}(/|$)`)
    );
    await expect(
      page.getByText(seed.other.title).first(),
      step("the other issue's page shows its title")
    ).toBeVisible();
    page.off("request", onRequest);
    expect(loads, step("the tap loads no new document")).toEqual([]);
    expect(await reloaded(page), step("the page keeps the document it had")).toBe(false);
    if (view === "the past version") {
      await page.goto(path);
      const bareKey = documentEditor(page)
        .locator("p", { hasText: "The bare key" })
        .getByRole("link", { name: new RegExp(seed.other.title) });
      await markDocument(page);
      await bareKey.tap();
      await expectInApp(page, seed, step("a tap on the key's title"));
    }
  }
});

for (const view of ["the past version", "the reading pane", "the comment"] as const) {
  // SLOW(>=2s): the view opened twice, a new page loaded and two moves to the other issue.
  // @firefox: the click each engine sends on a link (k-link-click's first row says why).
  test(`k-link-click: in ${view}, a plain click opens each link @firefox`, async ({ page }) => {
    const seed = await seedLinkSpec();
    await clickEachLink(page, seed, view);
  });
}

/** An issue whose spec holds the requirement `r1`, and whose plan holds a task that serves it
 *  (`:::plan_task{#t1 serves="dispatch://KEY/spec#b-r1"}`), at version 2, so its version 1 is a
 *  past version. The task's typed block draws its `serves` in its header, as a link to the spec's
 *  block. */
async function seedPlanTask(): Promise<{ readonly key: string; readonly reference: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r1}\nThe mirror replays the ledger.\n:::\n",
    title: "Mirror replay",
  });
  const reference = `dispatch://${issue.key}/spec#b-r1`;
  const plan = await createIssueArtifact(issue.key, {
    content: `# Plan\n\n:::plan_task{#t1 serves="${reference}"}\nReplay the ledger into the mirror.\n:::\n`,
    name: "plan.md",
  });
  await editArtifact(
    plan.artifact.id,
    { ops: [{ after: "end", markdown: "A later line.", op: "insert" }] },
    asker
  );
  return { key: issue.key, reference };
}

// SLOW(>=2s): a plan seeded at version 2, and its page and its version 1 each opened and left by
// a click.
// @firefox: the click each engine sends on a link (k-link-click's first row says why).
test("k-link-click: in the plan the reader edits and in its past version, a plain click on a task's serves link moves the page to the spec with no new load of the application @firefox", async ({
  page,
}) => {
  const seed = await seedPlanTask();
  await page.setViewportSize(WIDE);
  const plan = `/issues/${seed.key}/artifacts/plan-md`;
  for (const view of ["the plan the reader edits", "the plan's past version"] as const) {
    const step = `k-link-click: in ${view}, a click on the task's serves link`;
    let scope: Locator;
    if (view === "the plan the reader edits") {
      await page.goto(plan);
      await expect(page.getByRole("status", { name: "connected" })).toHaveText("connected");
      scope = documentEditor(page);
    } else {
      await page.goto(`${plan}?v=1`);
      scope = page
        .getByRole("region", { name: "Document version 1" })
        .getByRole("textbox", { name: "Document editor" });
    }
    // The link the task's header draws for its `serves` (`typed-block-drawing.ts`).
    const serves = scope.locator(
      `header[data-proof-block-summary] a[data-dispatch-href="${seed.reference}"]`
    );
    await expect(serves, `k-link-click: ${view} draws the task's serves link`).toBeVisible();
    await markDocument(page);
    // Bounded at `expectTimeout`, as the row's own assertions are: a link the page draws but that
    // takes no click fails here by name, where the click would wait out the action's timeout.
    await serves.click({ timeout: expectTimeout }).catch((error: unknown) => {
      throw new Error(`${step}: the link took no click within ${expectTimeout} ms`, {
        cause: error,
      });
    });
    await expect(page, `${step} moves the page to the spec`).toHaveURL(
      new RegExp(`/issues/${seed.key}/spec(?:[?#].*)?$`)
    );
    expect(await reloaded(page), `${step} loads no new document`).toBe(false);
  }
});

/** A person's press on `link` - a click, a Ctrl+click or a middle click - with the button held
 *  down for 150 ms, as a hand holds it, where Playwright's own `click` releases it at once, at the
 *  middle of the link's first line box, since a link the card wraps over two lines has words that
 *  are not its own inside its bounding box. Answers the address of the page it opened in
 *  `context` once that page has left `about:blank`, or `none` when no page opened within 5 s; a
 *  page it opened is closed (`withNewPage`). */
async function heldPressOpens(
  context: BrowserContext,
  page: Page,
  link: Locator,
  how: "click" | "Ctrl+click" | "middle click"
): Promise<string> {
  await page.mouse.move(1, 1);
  await expect(page.locator(`#${REF_PREVIEW_CARD_ID}`)).toBeHidden();
  await link.scrollIntoViewIfNeeded();
  // Read once the link is scrolled into view, where its line boxes are settled: the press goes to
  // the middle of its first line box, which is the link's own words wherever the card wraps it.
  const point = await link.evaluate((anchor) => {
    const line = anchor.getClientRects()[0];
    return line === undefined
      ? undefined
      : {
          x: line.left - anchor.getBoundingClientRect().left + line.width / 2,
          y: line.top - anchor.getBoundingClientRect().top + line.height / 2,
        };
  });
  if (point === undefined) throw new Error(`k-link-click: the link to ${how} is drawn`);
  return withNewPage(
    page,
    async () => {
      const opened = context.waitForEvent("page", { timeout: 5000 }).catch(() => undefined);
      await link.click({
        button: how === "middle click" ? "middle" : "left",
        delay: 150,
        modifiers: how === "Ctrl+click" ? ["ControlOrMeta"] : [],
        position: point,
      });
      return opened;
    },
    async (tab) => {
      if (tab === undefined) return "none";
      await tab.waitForURL((url) => url.href !== "about:blank", { timeout: 5000 }).catch(() => {});
      return tab.url();
    }
  );
}

/** Runs `press` on `link` and holds the element it pressed to still being in the page once the
 *  press has settled: connected, drawn, and still the one element `link` finds, not a link of
 *  the same name drawn again in its place; softly, so one run names every press that goes wrong.
 *  Answers what `press` answers. */
async function keepsPressedLink<T>(
  link: Locator,
  step: string,
  press: () => Promise<T>
): Promise<T> {
  // Held from before the press, the card at rest and folded, so the read after the press tells
  // this element from a link of the same name drawn again in its place.
  const pressed = await link.elementHandle();
  const answer = await press();
  expect
    .soft(
      // Read after the press has settled: `press` waited out the new page it may open, so a
      // fold or a draw again that the press set off has happened by now.
      await link.evaluateAll(
        (found, held) => ({
          connected: held.isConnected,
          same: found.length === 1 && found[0] === held,
          visible: held.checkVisibility(),
        }),
        pressed
      ),
      `${step} leaves the pressed link in the page`
    )
    .toEqual({ connected: true, same: true, visible: true });
  await pressed.dispose();
  return answer;
}

async function observeFoldedSource(
  page: Page,
  card: Locator,
  folded: Locator,
  link: Locator,
  seed: LinkSeed,
  step: string,
  press: () => Promise<string>
): Promise<string> {
  const [sourceCard, sourceHeader, disclosure, pressed] = await Promise.all([
    card.elementHandle(),
    page.getByTestId("issue-header").elementHandle(),
    folded.elementHandle(),
    link.elementHandle(),
  ]);
  const observation = await page.evaluateHandle(
    ({ sourceCard, sourceHeader, disclosure, pressed, destination }) => {
      const state = {
        folded: true,
        replyFocused: false,
        pressedLinkKept: true,
        navigations: 0,
        unmounted: false,
      };
      const atDestination = () =>
        location.pathname === destination || location.pathname.startsWith(`${destination}/`);

      const identityAttribute = sourceCard.hasAttribute("data-turn") ? "data-turn" : "data-testid";
      const identity = sourceCard.getAttribute(identityAttribute);
      if (identity === null) throw new Error("the source comment has no identity");
      const sourceSelector = `[${identityAttribute}="${CSS.escape(identity)}"]`;

      function pathTo(node: Node, stop: Node | null): Set<Node> {
        const path = new Set<Node>();
        for (let at: Node | null = node; at !== null && at !== stop; at = at.parentNode) {
          path.add(at);
        }
        return path;
      }

      const sourcePath = pathTo(sourceCard, null);
      const pressedPath = pathTo(pressed, sourceCard);
      const onFocus = (event: FocusEvent) => {
        const target = event.target;
        if (
          !state.unmounted &&
          sourceCard.isConnected &&
          target instanceof Element &&
          (target instanceof HTMLTextAreaElement || target.closest("[data-thread-reply]") !== null)
        ) {
          state.replyFocused = true;
        }
      };

      function recordChanges(records: MutationRecord[]): void {
        for (const record of records) {
          for (const node of record.addedNodes) {
            if (
              node instanceof Element &&
              (node.matches(sourceSelector) || node.querySelector(sourceSelector) !== null)
            ) {
              state.pressedLinkKept = false;
            }
          }
        }
        for (const [index, change] of records.entries()) {
          if (state.unmounted) break;
          if (
            change.type === "attributes" &&
            change.target === disclosure &&
            change.attributeName === "aria-expanded"
          ) {
            const next = records
              .slice(index + 1)
              .find(
                (record) =>
                  record.type === "attributes" &&
                  record.target === disclosure &&
                  record.attributeName === "aria-expanded"
              );
            const expanded =
              next === undefined ? disclosure.getAttribute("aria-expanded") : next.oldValue;
            if (expanded !== "false") state.folded = false;
          }
          for (const removed of change.removedNodes) {
            if (sourcePath.has(removed) || removed.contains(sourceCard)) {
              if (!atDestination() || sourceHeader.isConnected) state.pressedLinkKept = false;
              state.unmounted = true;
              break;
            }
            if (pressedPath.has(removed) || removed.contains(pressed))
              state.pressedLinkKept = false;
          }
        }
        if (!state.unmounted) {
          state.folded &&= disclosure.getAttribute("aria-expanded") === "false";
          state.pressedLinkKept &&=
            sourceCard.contains(pressed) && pressed.checkVisibility({ visibilityProperty: true });
        }
      }

      const observer = new MutationObserver(recordChanges);
      observer.observe(document, {
        attributeFilter: ["aria-expanded", "class", "hidden", "style"],
        attributeOldValue: true,
        childList: true,
        subtree: true,
      });
      document.addEventListener("focusin", onFocus, true);

      const { pushState, replaceState } = history;
      function observeBeforeNavigation(navigate: History["pushState"]): History["pushState"] {
        return function (this: History, ...args) {
          recordChanges(observer.takeRecords());
          const sourceWasMounted = !state.unmounted && sourceCard.isConnected && !atDestination();
          navigate.apply(this, args);
          if (sourceWasMounted && atDestination()) state.navigations += 1;
        };
      }
      history.pushState = observeBeforeNavigation(pushState);
      history.replaceState = observeBeforeNavigation(replaceState);

      return () => {
        recordChanges(observer.takeRecords());
        observer.disconnect();
        document.removeEventListener("focusin", onFocus, true);
        history.pushState = pushState;
        history.replaceState = replaceState;
        return state;
      };
    },
    { sourceCard, sourceHeader, disclosure, pressed, destination: `/issues/${seed.other.key}` }
  );

  try {
    const opened = await press();
    await expectInApp(page, seed, step);
    await expect(
      page.getByTestId("issue-header").getByRole("heading", {
        exact: true,
        level: 1,
        name: seed.other.title,
      }),
      `${step} renders the destination issue`
    ).toBeVisible();
    await expect(card, `${step} removes the source card when its view unmounts`).toHaveCount(0);
    return opened;
  } finally {
    const state = await observation.evaluate((finish) => finish()).catch(() => undefined);
    await Promise.all([
      sourceCard.dispose(),
      sourceHeader.dispose(),
      disclosure.dispose(),
      pressed.dispose(),
      observation.dispose(),
    ]);
    expect.soft(state?.folded, `${step} keeps the source comment folded`).toBe(true);
    expect
      .soft(state?.replyFocused, `${step} does not focus a Reply box in the source`)
      .toBe(false);
    expect
      .soft(state?.pressedLinkKept, `${step} keeps the original link until source unmount`)
      .toBe(true);
    expect.soft(state?.unmounted, `${step} unmounts its original source card`).toBe(true);
    expect
      .soft(state?.navigations ?? 0, `${step} navigates from its mounted source`)
      .toBeGreaterThan(0);
  }
}

for (const where of [
  "the Conversation tab's folded comment",
  "the spec margin's folded comment",
] as const) {
  // SLOW(>=2s): the Conversation tab or the spec opened for each of five presses.
  // @firefox: the click each engine sends on a link (k-link-click's first row says why).
  test(`k-link-click: in ${where}, a press on a link leaves the comment folded and the link in the page, and a Ctrl+click and a middle click open its dispatch:// link in a new page @firefox`, async ({
    context,
    page,
  }) => {
    test.setTimeout(240_000);
    const seed = await seedLinkSpec();
    // A web link's own new page is served, though this row reads only where it leaves the card:
    // headless Chromium opens a held Ctrl+click's or middle click's page at another site at
    // random, a plain page's link outside Dispatch included, so whether that page opens is read
    // where Dispatch opens it itself (the rows above).
    await context.route(`${OTHER_SITE}/**`, (route) =>
      route.fulfill({
        body: "<!doctype html><title>Another site</title><p>Another site.</p>",
        contentType: "text/html",
      })
    );
    await page.setViewportSize(WIDE);
    const reference = `dispatch://${seed.other.key}`;
    const margin = await createComment(seed.issueKey, {
      anchor: { artifact: "spec", quote: "names it too" },
      body: `Read [a page elsewhere](${AWAY}), see [the other issue](${reference}) and ${seed.other.key}.`,
    });
    // The folded card of each comment, as its page draws it: the comment's own turn on the
    // Conversation tab, and the margin's card of the comment anchored in the spec. Each card's
    // folded preview is one button that opens the thread, and it keeps its links live
    // (`MarkdownPreview`'s `links="live"`), whose host skips a press under a link: a link pressed
    // there opens the link and leaves the thread as it was, with no caret in its reply box.
    const card = () =>
      where === "the Conversation tab's folded comment"
        ? page.locator(`[data-turn="comment:${seed.commentId}"]`)
        : page.getByTestId(`margin-comment-${margin.id}`);
    const open = async () => {
      if (where === "the Conversation tab's folded comment") {
        await page.goto(`/issues/${seed.issueKey}/conversation`);
      } else {
        await openSpec(page, seed.issueKey, "names it too");
      }
    };
    const presses = [
      ["the web link", "click"],
      ["the web link", "Ctrl+click"],
      ["the web link", "middle click"],
      ["the dispatch:// link", "Ctrl+click"],
      ["the dispatch:// link", "middle click"],
    ] as const;
    for (const [name, how] of presses) {
      await open();
      // The press waits for the card to draw the bare key's title, the last thing the card
      // draws as it opens, so it never lands on words the card is still drawing.
      await expect(
        card().locator(`a[data-dispatch-ref="${reference}"]`).nth(1),
        `k-link-click: ${where} draws the key's title`
      ).toHaveAccessibleName(new RegExp(seed.other.title));
      const link =
        name === "the web link"
          ? card().getByRole("link", { exact: true, name: "a page elsewhere" })
          : card().locator(`a[data-dispatch-ref="${reference}"]`).first();
      await expect(link, `k-link-click: ${where} draws ${name}`).toBeVisible();
      // The card's own fold: the margin's card itself, or the card inside the turn.
      const folded = card().locator("xpath=descendant-or-self::*[@aria-expanded]").first();
      await expect(folded, `k-link-click: ${where} is folded`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      const at = page.url();
      const address = await keepsPressedLink(
        link,
        `k-link-click: in ${where}, a ${how} on ${name}`,
        () => heldPressOpens(context, page, link, how)
      );
      // Soft, so one run names every place and press that goes wrong.
      if (name === "the dispatch:// link") {
        expect
          .soft(address, `k-link-click: in ${where}, a ${how} on ${name} opens it in a new page`)
          .toMatch(new RegExp(`^${new URL(`/issues/${seed.other.key}`, at).href}(/|$)`));
      }
      expect
        .soft(page.url(), `k-link-click: in ${where}, a ${how} on ${name} keeps the page`)
        .toBe(at);
      await expect
        .soft(folded, `k-link-click: in ${where}, a ${how} on ${name} leaves the comment folded`)
        .toHaveAttribute("aria-expanded", "false");
      expect
        .soft(
          await page.evaluate(() => document.activeElement?.tagName),
          `k-link-click: in ${where}, a ${how} on ${name} puts no caret in a reply box`
        )
        .not.toBe("TEXTAREA");
    }
  });
}

// SLOW(>=2s): each folded view observes two five-second windows for unwanted tabs.
// @firefox: the click each engine sends on a link (k-link-click's first row says why).
test("k-link-click: in a folded comment on the Conversation tab and in the spec's margin, a click on its web link opens a new page, a click on its dispatch:// link or its key's title moves the page to the other issue, and a Ctrl+click and a middle click on its key's title open it in a new page, the comment staying folded and the pressed link in the page @firefox", async ({
  browser,
  page: conversationPage,
}) => {
  test.setTimeout(240_000);
  const seed = await seedLinkSpec();
  const reference = `dispatch://${seed.other.key}`;
  const margin = await createComment(seed.issueKey, {
    anchor: { artifact: "spec", quote: "names it too" },
    body: `Read [a page elsewhere](${AWAY}), see [the other issue](${reference}) and ${seed.other.key}.`,
  });
  // A click on the web link, and a Ctrl+click and a middle click on the key's title, open a new
  // page and keep the Dispatch page; a click on the `dispatch://` link or on the key's title
  // moves the Dispatch page itself.
  const presses = [
    ["the web link", "click"],
    ["the key's title", "Ctrl+click"],
    ["the key's title", "middle click"],
    ["the dispatch:// link", "click"],
    ["the key's title", "click"],
  ] as const;
  const checkFoldedLinks = async (
    page: Page,
    card: Locator,
    open: () => Promise<void>,
    where: string
  ) => {
    const context = page.context();
    await context.route(`${OTHER_SITE}/**`, (route) =>
      route.fulfill({
        body: "<!doctype html><title>Another site</title><p>Another site.</p>",
        contentType: "text/html",
      })
    );
    await page.setViewportSize(WIDE);
    await open();
    const source = page.url();
    for (const [name, how] of presses) {
      const step = `k-link-click: in ${where}, a ${how} on ${name}`;
      await expect(page, `${step} starts at the folded comment's address`).toHaveURL(source);
      // The bare key's title is the last thing the card draws as it opens (the row above).
      const title = card.locator(`a[data-dispatch-ref="${reference}"]`).nth(1);
      await expect(title, `k-link-click: ${where} draws the key's title`).toHaveAccessibleName(
        new RegExp(seed.other.title)
      );
      const link =
        name === "the web link"
          ? card.getByRole("link", { exact: true, name: "a page elsewhere" })
          : name === "the dispatch:// link"
            ? card.locator(`a[data-dispatch-ref="${reference}"]`).first()
            : title;
      await expect(link, `k-link-click: ${where} draws ${name}`).toBeVisible();
      const folded = card.locator("xpath=descendant-or-self::*[@aria-expanded]").first();
      await expect(folded, `k-link-click: ${where} is folded`).toHaveAttribute(
        "aria-expanded",
        "false"
      );
      // Clear focus left by the previous press before exercising the next gesture.
      await page.evaluate(() => {
        const focused = document.activeElement;
        if (focused instanceof HTMLElement) focused.blur();
      });
      await expect(page.locator("body"), `${step} starts with neutral focus`).toBeFocused();
      const at = page.url();

      if (how === "click" && name !== "the web link") {
        await markDocument(page);
        expect
          .soft(
            await observeFoldedSource(page, card, folded, link, seed, step, () =>
              heldPressOpens(context, page, link, how)
            ),
            `${step} opens no new page`
          )
          .toBe("none");
        if (name === "the dispatch:// link") await open();
        continue;
      }

      const address = await keepsPressedLink(link, step, () =>
        heldPressOpens(context, page, link, how)
      );
      // Soft, so one run names every place and press that goes wrong.
      if (name === "the web link") {
        expect.soft(address, `${step} opens a new page at ${AWAY}`).toBe(AWAY);
      } else {
        expect
          .soft(address, `${step} opens a new page at the other issue`)
          .toMatch(new RegExp(`^${new URL(`/issues/${seed.other.key}`, at).href}(/|$)`));
      }
      expect.soft(page.url(), `${step} keeps the Dispatch page at its address`).toBe(at);
      await expect
        .soft(folded, `${step} leaves the comment folded`)
        .toHaveAttribute("aria-expanded", "false");
      // The popup and the fold have settled, so an unexpected reply has had time to take focus.
      const replyFocus = await page.evaluate(() => {
        const active = document.activeElement;
        return active instanceof HTMLTextAreaElement ||
          active?.closest("[data-thread-reply]") != null
          ? `${active?.tagName} ${active?.getAttribute("aria-label") ?? ""}`
          : "none";
      });
      expect.soft(replyFocus, `${step} puts no caret in a reply box`).toBe("none");
      // Reuse the same folded view only after a press leaves its address, fold and reply intact.
      if (
        page.url() !== at ||
        replyFocus !== "none" ||
        !(await folded.evaluateAll(([card]) => card?.getAttribute("aria-expanded") === "false"))
      ) {
        await open();
      }
    }
  };

  await withAlice(browser, async (marginPage) => {
    expect(
      marginPage.context() !== conversationPage.context(),
      "folded views have independent popup contexts"
    ).toBe(true);
    const conversation = "the Conversation tab's folded comment";
    const specMargin = "the spec margin's folded comment";
    const results = await Promise.allSettled([
      test.step(conversation, () =>
        checkFoldedLinks(
          conversationPage,
          conversationPage.locator(`[data-turn="comment:${seed.commentId}"]`),
          async () => {
            await conversationPage.goto(`/issues/${seed.issueKey}/conversation`);
          },
          conversation
        )
      ),
      test.step(specMargin, () =>
        checkFoldedLinks(
          marginPage,
          marginPage.getByTestId(`margin-comment-${margin.id}`),
          () => openSpec(marginPage, seed.issueKey, "names it too"),
          specMargin
        )
      ),
    ]);
    for (const result of results) {
      if (result.status === "rejected") throw result.reason;
    }
  });
});

// SLOW(>=2s): the spec opened three times and a new page loaded.
// @firefox: the click each engine sends on a link (k-link-click's first row says why).
test("k-link-keys: in the spec the reader edits, Alt+Enter with the caret in a link or beside a key's title opens it and changes no text @firefox", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  await openLinkView(page, seed, "the editable spec");
  const before = await storedSpec(seed);

  // The caret into the web link's words, "Read a p|age elsewhere", by the arrow keys.
  await placeCaret(page, "before", "Read");
  for (let step = 0; step < 8; step += 1) await page.keyboard.press("ArrowRight");
  expect(
    await openedAddress(
      page,
      () => page.keyboard.press("Alt+Enter"),
      "k-link-keys: Alt+Enter in the web link"
    ),
    `k-link-keys: Alt+Enter in the web link opens a new page at ${AWAY}`
  ).toBe(AWAY);
  expect(await storedSpec(seed), "k-link-keys: Alt+Enter in the web link changes no text").toBe(
    before
  );

  // "See th|e other issue".
  await placeCaret(page, "before", "See");
  for (let step = 0; step < 6; step += 1) await page.keyboard.press("ArrowRight");
  await markDocument(page);
  await page.keyboard.press("Alt+Enter");
  await expectInApp(page, seed, "k-link-keys: Alt+Enter in the dispatch:// link");
  expect(
    await storedSpec(seed),
    "k-link-keys: Alt+Enter in the dispatch:// link changes no text"
  ).toBe(before);

  // The caret beside the key's title: one step on from the space before the key.
  await openLinkView(page, seed, "the editable spec");
  await placeCaret(page, "after", "The bare key");
  await page.keyboard.press("ArrowRight");
  await markDocument(page);
  await page.keyboard.press("Alt+Enter");
  await expectInApp(page, seed, "k-link-keys: Alt+Enter beside the key's title");
  expect(
    await storedSpec(seed),
    "k-link-keys: Alt+Enter beside the key's title changes no text"
  ).toBe(before);
});

/** One stop of the focus inside a scope: the text a reader sees on it, whether it draws anything
 *  at all (a box of some size holding visible text), its name, its `aria-label` else that text,
 *  and the text of the paragraph or list item it stands in, which tells two stops of the same
 *  text apart. */
interface TabStop {
  readonly text: string;
  readonly drawn: boolean;
  readonly name: string;
  readonly block: string;
}

/** Presses Tab from where the focus is until it has entered `scope` and left it again, at most
 *  `limit` times, and answers each stop inside it, in order. */
async function tabWalk(page: Page, scope: Locator, limit: number): Promise<TabStop[]> {
  const stops: TabStop[] = [];
  for (let press = 0; press < limit; press += 1) {
    await page.keyboard.press("Tab");
    // A Tab moves the focus inside its own key press, so this reads where it settled.
    const stop = await scope.evaluate((root): TabStop | null => {
      const active = document.activeElement;
      if (!(active instanceof HTMLElement) || !root.contains(active)) return null;
      const box = active.getBoundingClientRect();
      const text = active.innerText.trim();
      return {
        block: active.closest("p, li")?.textContent?.trim() ?? "",
        drawn: box.width > 0 && box.height > 0 && text !== "",
        name: active.getAttribute("aria-label") ?? text,
        text,
      };
    });
    if (stop !== null) {
      stops.push(stop);
    } else if (stops.length > 0) {
      break;
    }
  }
  return stops;
}

for (const view of ["the past version", "the reading pane"] as const) {
  // SLOW(>=2s): walks the document by Tab and opens three links with Enter.
  // @firefox: Firefox and Chromium report a different click detail for Enter.
  test(`k-link-keys: in ${view}, Tab reaches each link, the key's title included, and Enter opens it @firefox`, async ({
    page,
  }) => {
    const seed = await seedLinkSpec();
    let links = await openLinkView(page, seed, view);
    if (view === "the past version") {
      // The Version picker is named by its list and then the version it shows.
      await page.getByRole("button", { name: /^Version(?: |$)/ }).focus();
    } else {
      await page.keyboard.press("l");
      await expect(paneScroller(page), "k-link-keys: l puts the focus in the pane").toBeFocused();
    }
    const stops = await tabWalk(page, links.scope, 60);
    // The title drawn over the address link reads as the bare key's does, so the bare key's is
    // the stop of that text in the paragraph the bare key stands in.
    const order = [
      stops.findIndex((stop) => stop.text === "a page elsewhere"),
      stops.findIndex((stop) => stop.text === "the other issue"),
      stops.findIndex(
        (stop) => stop.name.includes(seed.other.title) && stop.block.startsWith("The bare key")
      ),
    ];
    expect(
      order.every((index, at) => index !== -1 && (at === 0 || index > (order[at - 1] ?? -1))),
      `k-link-keys: in ${view}, Tab reaches the web link, the dispatch:// link and the bare key's title in turn: ${JSON.stringify(stops.map((stop) => `${stop.text} (in "${stop.block}")`))}`
    ).toBe(true);
    expect(
      stops.filter((stop) => !stop.drawn),
      `k-link-keys: in ${view}, Tab stops on nothing that draws nothing`
    ).toEqual([]);

    await links.away.focus();
    expect(
      await openedAddress(
        page,
        () => page.keyboard.press("Enter"),
        `k-link-keys: in ${view}, Enter on the web link`
      ),
      `k-link-keys: in ${view}, Enter on the web link opens a new page at ${AWAY}`
    ).toBe(AWAY);
    await links.issue.focus();
    await markDocument(page);
    await page.keyboard.press("Enter");
    await expectInApp(page, seed, `k-link-keys: in ${view}, Enter on the dispatch:// link`);
    links = await openLinkView(page, seed, view);
    await links.key.focus();
    await markDocument(page);
    await page.keyboard.press("Enter");
    await expectInApp(page, seed, `k-link-keys: in ${view}, Enter on the key's title`);
  });
}

// SLOW(>=2s): seeds a conversation and plan, opens both links with two gestures, and holds a new tab blank.
test("k-link-click: a comment's Plan and Conversation links use their own routes in both tabs @firefox", async ({
  browserName,
  page,
}) => {
  const seed = await seedLinkSpec();
  await createIssueArtifact(seed.other.key, { content: "# Replay steps\n", name: "plan.md" });
  const comment = await createComment(seed.issueKey, {
    body: `[Read the Plan](dispatch://${seed.other.key}/plan) or [Read the Conversation](dispatch://${seed.other.key}/conversation).`,
  });
  const source = `/issues/${seed.issueKey}/conversation`;
  for (const [name, part] of [
    ["Read the Plan", "plan"],
    ["Read the Conversation", "conversation"],
  ] as const) {
    await page.goto(source);
    const link = page.locator(`[data-turn="comment:${comment.id}"]`).getByRole("link", { name });
    const path = `/issues/${seed.other.key}/${part}`;
    await expect(link).toHaveAttribute("href", path);
    const original = page.url();
    expect(
      await openedAddress(page, () => link.click({ modifiers: ["ControlOrMeta"] }), name)
    ).toBe(new URL(path, original).href);
    expect(page.url()).toBe(original);
    await markDocument(page);
    await link.click();
    await expect(page).toHaveURL(new URL(path, original).href);
    expect(await reloaded(page)).toBe(false);
  }

  if (browserName === "chromium") {
    const step = "a Chromium popup that starts on a loaded blank document";
    const context = page.context();
    expect(
      await openedAddress(
        page,
        async () => {
          const [popup] = await Promise.all([
            context.waitForEvent("page", { timeout: expectTimeout }),
            page.evaluate(() => {
              window.open("about:blank", "_blank", "noopener");
            }),
          ]);
          await expect(popup, `${step} starts blank`).toHaveURL("about:blank");
          await popup.waitForLoadState("domcontentloaded", { timeout: expectTimeout });
          await popup.evaluate((destination) => {
            window.setTimeout(() => window.location.assign(destination), 500);
          }, AWAY);
        },
        step
      ),
      `${step} opens the exact destination`
    ).toBe(AWAY);
  }
});

// SLOW(>=2s): opens and connects a live editor, then changes access and drives native browser focus.
test("k-link-keys: an existing editor gives its bare key a Tab stop when it becomes read-only @firefox", async ({
  page,
}) => {
  const seed = await seedLinkSpec();
  await installEditorHandles(page);
  const { issue, key, scope } = await openLinkView(page, seed, "the editable spec");
  const path = `/issues/${seed.other.key}`;
  await expect(issue).toHaveAttribute("href", path);
  await expect(key).toHaveAttribute("href", path);
  await expect(key).toHaveAttribute("tabindex", "-1");
  await expect
    .poll(() => scope.evaluate((element) => window.__dispatchEditorHandles?.has(element)))
    .toBe(true);
  await scope.evaluate((element) => {
    const handle = window.__dispatchEditorHandles?.get(element);
    if (handle === undefined) throw new Error("live editor has no handle");
    handle.setAccess("read");
  });
  await expect(scope).toHaveAttribute("contenteditable", "false");
  await expect(key).not.toHaveAttribute("tabindex", "-1");
  await issue.focus();
  await page.keyboard.press("Tab");
  await expect(key).toBeFocused();
  await markDocument(page);
  await page.keyboard.press("Enter");
  await expectInApp(page, seed, "Enter on the existing bare key after the access change");
});

// SLOW(>=2s): connects a live editor and loads a reserved tab after a held server response.
test("k-link-click: a pinned new tab has no opener and loads its version after a later same-tab choice @firefox", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({
    project: "CORE",
    title: "Pinned replay",
    spec: "Older words.",
  });
  const host = await createIssue({
    project: "CORE",
    title: "Choose a link",
    spec: `[Read the old replay](dispatch://${other.key}/spec#b-replay@v1)\n\n[Read the current issue](dispatch://${other.key})\n`,
  });
  const release = Promise.withResolvers<void>();
  let held = false;
  await page.route(readsLinkedDocument(other.key, "spec"), async (route) => {
    held = true;
    await release.promise;
    await route.continue();
  });
  try {
    await openSpec(page, host.key, "Read the current issue");
    const editor = documentEditor(page);
    const first = editor.getByRole("link", { name: "Read the old replay" });
    const [tab] = await Promise.all([
      context.waitForEvent("page", { timeout: expectTimeout }),
      first.click({ modifiers: ["ControlOrMeta"] }),
    ]);
    await expect
      .poll(() => held, { message: "the pinned tab is waiting for a real slug answer" })
      .toBe(true);
    expect(tab.url()).toBe("about:blank");
    expect(await tab.evaluate(() => window.opener === null)).toBe(true);
    const destination = new URL(`/issues/${other.key}`, page.url()).href;
    await editor.getByRole("link", { name: "Read the current issue" }).click();
    await expect(page).toHaveURL(destination);
    release.resolve();
    await expect(tab).toHaveURL(`${destination}/artifacts/spec?v=1#b-replay`);
    expect(await tab.evaluate(() => window.opener === null)).toBe(true);
    await expect(page).toHaveURL(destination);
    await tab.close();
  } finally {
    release.resolve();
  }
});

// SLOW(>=2s): resolves the historical title and opens both a reference preview and a new tab.
test("k-link-click: a same-site web title opens its reference preview and keeps the exact page address @firefox", async ({
  page,
}) => {
  await page.goto("/");
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({ project: "CORE", title: "A served reference target" });
  const destination = new URL(`/issues/${target.key}/conversation?proof=kept`, page.url());
  const host = await createIssue({
    project: "CORE",
    title: "A document with a web address",
    spec: `Read ${destination.href} for the decision.`,
  });
  await page.goto(`/issues/${host.key}/artifacts/spec?v=1`);
  const scope = documentEditor(page);
  await expect(scope).toHaveAttribute("contenteditable", "false");
  const title = scope.getByRole("link", { name: /A served reference target/ });
  await title.focus();
  await expect(title).toBeFocused();
  const preview = page.locator(`#${REF_PREVIEW_CARD_ID}`);
  await expect(
    preview,
    "the same-site web title opens its Dispatch reference preview"
  ).toContainText("A served reference target");
  await expect(title).toHaveAttribute("data-dispatch-ref", `dispatch://${target.key}`);
  await expect(title).toHaveAttribute("href", destination.href);
  const source = page.url();
  expect(
    await openedAddress(
      page,
      () => title.click({ modifiers: ["ControlOrMeta"] }),
      "modified web title"
    )
  ).toBe(destination.href);
  expect(page.url()).toBe(source);
  await markDocument(page);
  await title.click();
  await expect(page).toHaveURL(destination.href);
  expect(await reloaded(page)).toBe(false);
});
