/** @stack real the card draws the server's approval request, its documents and its replies */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  deleteComment,
  getInbox,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { nextFrames } from "./frames";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { centerOf, touchDrag } from "./touch";

const INBOX = "/?assignee=everyone";
const agent = { actor: { id: "e2e-reply-lines", kind: "session" as const }, as: "agent" as const };
const alice = { login: "alice" };
const SPEC_HEADING = "Ledger cluster move";
const VERIFICATION_HEADING = "Verification";
const QUOTED = "The mirror moves first and the ledger one day later.";
const SPEC = `# ${SPEC_HEADING}\n\n${QUOTED}\n`;
const STEPS = Array.from(
  { length: 30 },
  (_, at) =>
    `Step ${at + 1}. The ledger reads each lease once, and a part of the mirror waits for it while the two of them still differ by a few minutes.`
);
const REPLIES = [
  { body: "Step 2 says about 25 minutes. Is that measured?", by: agent },
  { body: "Measured on staging last Thursday: 23 minutes.", by: alice },
  { body: `Then the plan holds as written:\n\n> ${QUOTED}`, by: agent },
] as const;
const WIDTHS = [1440, 1024, 390] as const;
const SCHEMES = ["light", "dark"] as const;

interface Line {
  readonly above: number;
  readonly below: number;
  readonly bottom: number;
  readonly colour: string;
  readonly left: number;
  readonly owner: string;
  readonly right: number;
  readonly thickness: number;
  readonly top: number;
}

interface Drawn {
  readonly documentsBottom: number | null;
  readonly documentsTop: number | null;
  readonly lastReplyBottom: number | null;
  readonly lines: readonly Line[];
}

async function seedApproval(
  key: string,
  {
    documents,
    replies,
    spec = SPEC,
  }: {
    documents: 1 | 2;
    replies: readonly { body: string; by: object }[];
    spec?: string;
  }
): Promise<{ id: string; key: string }> {
  await createProject({ key, name: `Ledger ${key}` });
  const issue = await createIssue({
    project: key,
    spec,
    title: "Ledger cluster move",
  });
  if (documents === 2) {
    await createIssueArtifact(
      issue.key,
      {
        content: `# ${VERIFICATION_HEADING}\n\nThe ledger reads each lease once.\n`,
        name: "verification.md",
      },
      agent
    );
  }
  const { ask } = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { include_verification: documents === 2, summary: "The mirror-first plan." },
      agent
    )
  );
  for (const reply of replies) {
    await createComment(issue.key, { ask_id: ask.id, body: reply.body }, reply.by);
  }
  return { id: ask.id, key: issue.key };
}

async function openInInbox(page: Page, width: number | null, id: string): Promise<Locator> {
  if (width !== null) await page.setViewportSize({ height: 900, width });
  await page.goto(INBOX);
  await selectRow(page, id);
  const card = (width === null || width < 1024 ? readingView(page) : inboxPane(page)).locator(
    "article[data-ask-card]"
  );
  await expect(card.locator("[data-ask-card-head]"), "the card's head").toBeVisible();
  return card;
}

async function openInThreads(page: Page, width: number, key: string, id: string): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  await page.goto(`${buildIssuePath({ key, kind: "threads", record: id })}?threads=1`);
  const card = page.locator(
    "#issue-threads-panel [data-testid='inbox-pane'] article[data-ask-card]"
  );
  await expect(card.locator("[data-ask-card-head]"), "the card's head").toBeVisible();
  return card;
}

async function documentDrawn(card: Locator, tabs: boolean): Promise<void> {
  await expect(
    card.locator("[data-ask-documents]").getByRole("heading", { level: 1, name: SPEC_HEADING }),
    "the document"
  ).toBeVisible();
  await expect(card.locator("[data-approval-document-tab]")).toHaveCount(tabs ? 2 : 0);
}

async function allReplies(card: Locator): Promise<void> {
  const replies = card.locator("[data-ask-thread] [data-reply]");
  await expect(replies.last(), "the last reply").toContainText(QUOTED);
  const earlier = card.getByRole("button", { name: /^Show \d+ earlier repl/ });
  if (await earlier.isVisible()) await earlier.click();
  await expect(replies).toHaveCount(REPLIES.length);
}

async function readOn(page: Page, scroller: Locator, byTouch: boolean): Promise<void> {
  const { x, y } = await centerOf(scroller);
  if (byTouch) {
    for (let drag = 0; drag < 3; drag += 1) {
      await touchDrag(page, { x, y: y + 120 }, { x, y: y - 120 }, 0);
    }
    return;
  }
  await page.mouse.move(x, y);
  await page.mouse.wheel(0, 1200);
}

async function drawnLines(page: Page, card: Locator): Promise<Drawn> {
  await nextFrames(page);
  return card.evaluate((frame) => {
    const body = frame.querySelector("[data-ask-body]");
    if (body === null) throw new Error("the card draws no body");
    const column = body.getBoundingClientRect();
    const all = [...body.querySelectorAll<HTMLElement>("*")];
    const outside = (element: Element) =>
      element.closest("[data-held-foot], [data-ask-card-head]") !== null;
    const drawnInFlow = (element: HTMLElement) => {
      const style = getComputedStyle(element);
      return (
        element.getBoundingClientRect().height > 0 &&
        style.visibility !== "hidden" &&
        style.position !== "absolute" &&
        style.position !== "fixed" &&
        !outside(element)
      );
    };
    const precedes = (one: Element, other: Element) =>
      !one.contains(other) &&
      !other.contains(one) &&
      (one.compareDocumentPosition(other) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    const lines: Line[] = [];
    for (const element of all) {
      if (outside(element) || element.parentElement?.closest("[data-ask-documents]") != null) {
        continue;
      }
      const own = getComputedStyle(element);
      const lead = getComputedStyle(element, "::before");
      const box = element.getBoundingClientRect();
      if (box.width < column.width * 0.9 || box.height === 0) continue;
      for (const side of ["top", "bottom"] as const) {
        const style = side === "top" && lead.display === "block" ? lead : own;
        const thickness = Number.parseFloat(style.getPropertyValue(`border-${side}-width`));
        const kind = style.getPropertyValue(`border-${side}-style`);
        const colour = style.getPropertyValue(`border-${side}-color`);
        const clear =
          colour === "transparent" ||
          /rgba\([^)]*,\s*0\)$/.test(colour) ||
          /\/\s*0\)$/.test(colour);
        if (!(thickness > 0) || kind === "none" || kind === "hidden" || clear) continue;
        const top = side === "top" ? box.top : box.bottom - thickness;
        const bottom = top + thickness;
        const inside = all.filter((other) => other !== element && element.contains(other));
        const before = side === "top" ? all.filter((other) => precedes(other, element)) : inside;
        const after = side === "top" ? inside : all.filter((other) => precedes(element, other));
        const bottoms = before
          .filter(drawnInFlow)
          .map((other) => other.getBoundingClientRect().bottom)
          .filter((edge) => edge <= top + 0.5);
        const tops = after
          .filter(drawnInFlow)
          .map((other) => other.getBoundingClientRect().top)
          .filter((edge) => edge >= bottom - 0.5);
        lines.push({
          above: bottoms.length === 0 ? Number.NaN : top - Math.max(...bottoms),
          below: tops.length === 0 ? Number.NaN : Math.min(...tops) - bottom,
          bottom,
          colour,
          left: box.left,
          owner: element.matches("[data-ask-thread]")
            ? "thread"
            : element.matches("[data-ask-documents]")
              ? "documents"
              : `${element.tagName.toLowerCase()}${[...element.attributes]
                  .filter(({ name }) => name.startsWith("data-"))
                  .map(({ name }) => `[${name}]`)
                  .join("")}`,
          right: box.right,
          thickness,
          top,
        });
      }
    }
    lines.sort((one, other) => one.top - other.top);
    const replies = [...body.querySelectorAll("[data-ask-thread] [data-reply]")].map((reply) =>
      reply.getBoundingClientRect()
    );
    const documents = [...(body.querySelector("[data-ask-documents]")?.querySelectorAll("*") ?? [])]
      .map((part) => part.getBoundingClientRect())
      .filter((part) => part.height > 0);
    return {
      documentsBottom:
        documents.length === 0 ? null : Math.max(...documents.map((part) => part.bottom)),
      documentsTop: documents.length === 0 ? null : Math.min(...documents.map((part) => part.top)),
      lastReplyBottom:
        replies.length === 0 ? null : Math.max(...replies.map((reply) => reply.bottom)),
      lines,
    };
  });
}

function lineOf(drawn: Drawn, owner: string): Line | undefined {
  return drawn.lines.find((line) => line.owner === owner);
}

function expectNoDoubledLine(drawn: Drawn, at: string): void {
  const close = drawn.lines.flatMap((line, index) => {
    const next = drawn.lines[index + 1];
    return next === undefined || next.top - line.bottom >= 8
      ? []
      : [`${line.owner} and ${next.owner}`];
  });
  expect(close, `${at}: two lines less than 8 px apart`).toEqual([]);
}

function expectSameLine(upper: Line, lower: Line, at: string): void {
  expect(lower.colour, `${at}: the colour of the line above the documents`).toBe(upper.colour);
  expect(lower.thickness, `${at}: its thickness`).toBe(upper.thickness);
  for (const edge of ["left", "right", "above", "below"] as const) {
    expect(
      Math.abs(lower[edge] - upper[edge]),
      `${at}: its ${edge} (${lower[edge]}) against the line above the replies (${upper[edge]})`
    ).toBeLessThanOrEqual(1);
  }
}

function expectRepliesThenLineThenDocuments(drawn: Drawn, at: string): Line {
  const lower = lineOf(drawn, "documents");
  expect(lower, `${at}: a line between the last reply and the documents`).toBeDefined();
  if (lower === undefined) throw new Error(`${at}: no line above the documents`);
  const upper = lineOf(drawn, "thread");
  expect(upper, `${at}: the line above the replies`).toBeDefined();
  if (upper === undefined) throw new Error(`${at}: no line above the replies`);
  expect(lower.top, `${at}: the line stands below the last reply`).toBeGreaterThanOrEqual(
    drawn.lastReplyBottom ?? Number.POSITIVE_INFINITY
  );
  expect(lower.bottom, `${at}: and above the documents`).toBeLessThanOrEqual(
    drawn.documentsTop ?? Number.NEGATIVE_INFINITY
  );
  expectSameLine(upper, lower, at);
  expectNoDoubledLine(drawn, at);
  return lower;
}

function expectNoLineAfterReplies(drawn: Drawn, at: string): void {
  const last = drawn.lastReplyBottom ?? Number.NEGATIVE_INFINITY;
  expect(
    drawn.lines.filter((line) => line.top >= last).map((line) => line.owner),
    `${at}: lines after the last reply`
  ).toEqual([]);
  expectNoDoubledLine(drawn, at);
}

async function tabbables(scope: Locator): Promise<number> {
  return scope.evaluate((root) => {
    const found = [
      ...root.querySelectorAll<HTMLElement>(
        "a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]"
      ),
    ].filter(
      (element) =>
        element.tabIndex >= 0 &&
        element.getBoundingClientRect().height > 0 &&
        getComputedStyle(element).visibility !== "hidden"
    );
    for (const [index, element] of found.entries()) {
      element.setAttribute("data-test-tabbable", String(index));
    }
    return found.length;
  });
}

async function ringTop(page: Page): Promise<{ name: string; top: number }> {
  return page.evaluate(() => {
    const focused = document.activeElement;
    if (!(focused instanceof HTMLElement)) throw new Error("nothing has the focus");
    const style = getComputedStyle(focused);
    const outline =
      style.outlineStyle === "none"
        ? 0
        : Number.parseFloat(style.outlineWidth) + Number.parseFloat(style.outlineOffset);
    const shadow = Math.max(
      0,
      ...[...style.boxShadow.matchAll(/(-?[\d.]+)px (-?[\d.]+)px (-?[\d.]+)px (-?[\d.]+)px/g)].map(
        (match) => Number(match[4]) + Number(match[3]) - Number(match[2])
      )
    );
    return {
      name: `${focused.tagName.toLowerCase()} ${focused.textContent?.trim().slice(0, 40) ?? ""}`,
      top: focused.getBoundingClientRect().top - Math.max(outline, shadow),
    };
  });
}

// SLOW(>=2s): one approval of two documents with three replies, its card read in the Inbox at three widths, light and dark.
test("in the Inbox an approval's replies end in a line like the one above them, with the same space above and below, before its documents at 390, 1024 and 1440 px, light and dark, and Tab and Shift+Tab still cross it", async ({
  page,
}) => {
  const { id } = await seedApproval("LDG", { documents: 2, replies: REPLIES });
  for (const width of WIDTHS) {
    const card = await openInInbox(page, width, id);
    await documentDrawn(card, true);
    await allReplies(card);
    for (const scheme of SCHEMES) {
      await page.emulateMedia({ colorScheme: scheme });
      const at = `${width} px, ${scheme}`;
      const drawn = await drawnLines(page, card);
      console.log(`LINES ${at} ${JSON.stringify(drawn)}`);
      expectRepliesThenLineThenDocuments(drawn, at);
    }
    await page.emulateMedia({ colorScheme: "light" });

    const thread = card.locator("[data-ask-thread]");
    const documents = card.locator("[data-ask-documents]");
    const inThread = await tabbables(thread);
    expect(inThread, `${width} px: a control in the thread`).toBeGreaterThan(0);
    const last = thread.locator(`[data-test-tabbable="${inThread - 1}"]`);
    expect(await tabbables(documents), `${width} px: a control in the documents`).toBeGreaterThan(
      0
    );
    const first = documents.locator('[data-test-tabbable="0"]');
    await last.focus();
    await page.keyboard.press("Tab");
    await expect(first, `${width} px: Tab from the thread's last control`).toBeFocused();
    const ring = await ringTop(page);
    const lower = lineOf(await drawnLines(page, card), "documents");
    console.log(`FOCUS ${width} ${JSON.stringify({ line: lower, ring })}`);
    expect(
      ring.top,
      `${width} px: the focus ring of ${ring.name} stands clear below the line`
    ).toBeGreaterThanOrEqual(lower?.bottom ?? Number.POSITIVE_INFINITY);
    await page.keyboard.press("Shift+Tab");
    await expect(last, `${width} px: Shift+Tab back to the thread's last control`).toBeFocused();
  }
});

// SLOW(>=2s): one approval of two documents with three replies, its card read in the phone's reading view, light and dark.
test("on a phone an approval's replies end in a line like the one above them before its documents, light and dark @phone @phone-only", async ({
  page,
}) => {
  const { id } = await seedApproval("LDP", { documents: 2, replies: REPLIES });
  const card = await openInInbox(page, null, id);
  await documentDrawn(card, true);
  await allReplies(card);
  for (const scheme of SCHEMES) {
    await page.emulateMedia({ colorScheme: scheme });
    const at = `phone, ${scheme}`;
    const drawn = await drawnLines(page, card);
    console.log(`LINES ${at} ${JSON.stringify(drawn)}`);
    expectRepliesThenLineThenDocuments(drawn, at);
  }
});

// SLOW(>=2s): one approval of two documents with three replies, its thread read in the issue's Threads tab at three widths, light and dark.
test("in an issue's Threads tab an approval's card draws no documents, its line above the replies, and no line after them at 390, 1024 and 1440 px, light and dark", async ({
  page,
}) => {
  const { id, key } = await seedApproval("LDT", { documents: 2, replies: REPLIES });
  for (const width of WIDTHS) {
    const card = await openInThreads(page, width, key, id);
    await allReplies(card);
    await expect(card.locator("[data-ask-documents]"), `${width} px: documents`).toHaveCount(0);
    for (const scheme of SCHEMES) {
      await page.emulateMedia({ colorScheme: scheme });
      const at = `${width} px, ${scheme}, Threads`;
      const drawn = await drawnLines(page, card);
      console.log(`LINES ${at} ${JSON.stringify(drawn)}`);
      expect(lineOf(drawn, "thread"), `${at}: the line above the replies`).toBeDefined();
      expectNoLineAfterReplies(drawn, at);
    }
    await page.emulateMedia({ colorScheme: "light" });
  }
});

// SLOW(>=2s): five approvals, a question and a decision seeded, each card read in the Inbox at 1440 px.
test("at 1440 px a line stands between the replies and the documents only where both are drawn: one reply that ends in a quote over one document, folded replies, no reply, an own unsent reply, a question and a decision whose document comes first", async ({
  page,
}) => {
  const quoted = await seedApproval("ONE", {
    documents: 1,
    replies: [{ body: `Then it holds:\n\n> ${QUOTED}`, by: agent }],
  });
  const folded = await seedApproval("FLD", {
    documents: 2,
    replies: ["First.", "Second.", "Third.", "Fourth."].map((body) => ({
      body: `${body} The mirror catches up within the hour.`,
      by: alice,
    })),
  });
  const bare = await seedApproval("BAR", { documents: 2, replies: [] });
  const unsent = await seedApproval("UNS", { documents: 2, replies: [] });
  await createProject({ key: "QST", name: "Question" });
  const questionIssue = await createIssue({ project: "QST", title: "Lease mirror" });
  const question = await createAsk(
    questionIssue.key,
    {
      options: [{ label: "Keep retrying" }, { label: "Hand back at once" }],
      question: "Should the mirror keep retrying a refused lease?",
    },
    agent
  );
  for (const reply of REPLIES.slice(0, 2)) {
    await createComment(questionIssue.key, { ask_id: question.id, body: reply.body }, reply.by);
  }
  await createProject({ key: "DCN", name: "Decision" });
  const decisionIssue = await createIssue({
    project: "DCN",
    spec: [
      `# ${SPEC_HEADING}`,
      "",
      QUOTED,
      "",
      ':::ask{#lease-window urgency="med" multiple="false" state="open"}',
      "Which window does the mirror hold the lease for?",
      "",
      "- One minute",
      "- One hour",
      ":::",
      "",
    ].join("\n"),
    title: "Lease window",
  });
  let decision = "";
  await expect
    .poll(async () => {
      decision = (await getInbox()).find((row) => row.block_id === "lease-window")?.id ?? "";
      return decision;
    })
    .not.toBe("");
  for (const reply of REPLIES.slice(0, 2)) {
    await createComment(decisionIssue.key, { ask_id: decision, body: reply.body }, reply.by);
  }

  const one = await openInInbox(page, 1440, quoted.id);
  await documentDrawn(one, false);
  await expect(one.locator("[data-ask-thread] blockquote")).toBeVisible();
  const oneDrawn = await drawnLines(page, one);
  console.log(`LINES one reply that ends in a quote ${JSON.stringify(oneDrawn)}`);
  const upper = lineOf(oneDrawn, "thread");
  expect(upper, "one reply: the line above the replies").toBeDefined();
  if (upper === undefined) throw new Error("one reply: no line above the replies");

  const fold = await openInInbox(page, 1440, folded.id);
  await documentDrawn(fold, true);
  const earlier = fold.getByRole("button", { exact: true, name: "Show 2 earlier replies" });
  await expect(earlier).toBeVisible();
  const foldDrawn = await drawnLines(page, fold);
  console.log(`LINES folded ${JSON.stringify(foldDrawn)}`);
  const earlierTop = (await earlier.boundingBox())?.y ?? Number.POSITIVE_INFINITY;

  for (const [what, seeded] of [
    ["no reply", bare],
    ["an own unsent reply", unsent],
  ] as const) {
    if (seeded === unsent) {
      await page.evaluate(
        ([askId, text]) => {
          window.sessionStorage.setItem(
            `dispatch.draft:reply:${askId}`,
            JSON.stringify({ login: "alice", text, version: 1, writtenSettled: true })
          );
        },
        [unsent.id, "Keep the mirror first."] as const
      );
    }
    const card = await openInInbox(page, 1440, seeded.id);
    await documentDrawn(card, true);
    if (seeded === unsent) {
      await expect(card.getByTestId("ask-unsent-reply"), "the unsent reply").toBeVisible();
    }
    const drawn = await drawnLines(page, card);
    console.log(`LINES ${what} ${JSON.stringify(drawn)}`);
    expect(
      drawn.lines.filter((line) => line.owner === "thread" || line.owner === "documents"),
      `${what}: a line of the thread or of the documents`
    ).toEqual([]);
    expectNoDoubledLine(drawn, what);
  }

  const asked = await openInInbox(page, 1440, question.id);
  await expect(asked.locator("[data-ask-thread] [data-reply]")).toHaveCount(2);
  const askedDrawn = await drawnLines(page, asked);
  console.log(`LINES question ${JSON.stringify(askedDrawn)}`);
  expect(lineOf(askedDrawn, "thread"), "a question: the line above its replies").toBeDefined();
  expectNoLineAfterReplies(askedDrawn, "a question");

  const decided = await openInInbox(page, 1440, decision);
  await expect(decided.locator("[data-ask-thread] [data-reply]")).toHaveCount(2);
  await expect(
    decided.locator("[data-ask-documents]").getByRole("heading", { level: 1, name: SPEC_HEADING })
  ).toBeVisible();
  const decidedDrawn = await drawnLines(page, decided);
  console.log(`LINES decision ${JSON.stringify(decidedDrawn)}`);
  const decisionLine = lineOf(decidedDrawn, "thread");
  expect(decisionLine, "a decision: the line between its document and its replies").toBeDefined();
  if (decisionLine === undefined) throw new Error("a decision: no line to compare");
  expect(decisionLine.top, "a decision: the line stands below its document").toBeGreaterThanOrEqual(
    decidedDrawn.documentsBottom ?? Number.POSITIVE_INFINITY
  );
  expectSameLine(upper, decisionLine, "a decision whose document comes first");
  expectNoLineAfterReplies(decidedDrawn, "a decision");

  expectRepliesThenLineThenDocuments(oneDrawn, "one reply that ends in a quote");
  const foldLine = expectRepliesThenLineThenDocuments(foldDrawn, "folded replies");
  expect(earlierTop, "the fold stands above the line").toBeLessThan(foldLine.top);
});

interface ReadParagraph {
  readonly text: string | null;
  readonly top: number;
}

function paragraphInTheMiddle(scroller: Locator): Promise<ReadParagraph> {
  return settledValue("the paragraph in the middle of the card", () =>
    scroller.evaluate((column) => {
      const box = column.getBoundingClientRect();
      const middle = box.top + box.height / 2;
      const paragraph = [...column.querySelectorAll("[data-ask-documents] p")].find(
        (words) => words.getBoundingClientRect().bottom > middle
      );
      if (paragraph === undefined) throw new Error("no paragraph in the middle of the card");
      return { text: paragraph.textContent, top: paragraph.getBoundingClientRect().top };
    })
  );
}

async function expectSamePlace(
  page: Page,
  card: Locator,
  before: ReadParagraph,
  at: string
): Promise<void> {
  const now = await paragraphInTheMiddle(card.locator("[data-inbox-pane-scroller]"));
  console.log(`READING ${at} ${JSON.stringify({ before, now })}`);
  expect(now.text, `${at}: the paragraph the person reads`).toBe(before.text);
  expect(Math.abs(now.top - before.top), `${at}: how far that paragraph moved`).toBeLessThanOrEqual(
    1
  );
  expectRepliesThenLineThenDocuments(await drawnLines(page, card), at);
}

// SLOW(>=2s): one approval of a long document, read at its middle while its only reply arrives and is deleted, with the mouse at 1440 px and by touch on the phone.
test("a person who reads in the middle of an approval's document keeps the paragraph where it is when the first reply arrives with its line and when that reply is deleted @phone", async ({
  isMobile,
  page,
}) => {
  const { id, key } = await seedApproval("MID", {
    documents: 1,
    replies: [],
    spec: `${SPEC}\n${STEPS.join("\n\n")}\n`,
  });
  const card = await openInInbox(page, isMobile ? null : 1440, id);
  await documentDrawn(card, false);
  const scroller = card.locator("[data-inbox-pane-scroller]");
  await readOn(page, scroller, isMobile);
  const before = await paragraphInTheMiddle(scroller);
  expect(before.text, "the person reads a step of the document").toMatch(/^Step \d+\. /);

  const replies = card.locator("[data-ask-thread] [data-reply]");
  const reply = await createComment(key, { ask_id: id, body: REPLIES[0].body }, agent);
  await expect(replies).toContainText([REPLIES[0].body]);
  await expectSamePlace(page, card, before, "the first reply");

  await deleteComment(reply.id, agent);
  await expect(replies).toContainText(["Deleted by"]);
  await expectSamePlace(page, card, before, "the reply deleted");
});

for (const { from, seen, width } of [
  { from: 0, seen: "at the very top", width: 1440 },
  { from: 24, seen: "a little below the top", width: 1280 },
] as const) {
  // SLOW(>=2s): one approval of a long document, seen from the top of its card while three long replies arrive.
  test(`a person ${seen} of an approval's card keeps the paragraph in the middle of the pane where it is when long replies arrive above it, at ${width} px`, async ({
    page,
  }) => {
    const { id, key } = await seedApproval("TOP", {
      documents: 1,
      replies: [],
      spec: `${SPEC}\n${STEPS.join("\n\n")}\n`,
    });
    const card = await openInInbox(page, width, id);
    await documentDrawn(card, false);
    const scroller = card.locator("[data-inbox-pane-scroller]");
    await scroller.evaluate((column, top) => {
      column.scrollTop = top;
    }, from);
    const before = await paragraphInTheMiddle(scroller);
    const body = STEPS.slice(0, 4).join(" ");
    for (const count of ["First", "Second", "Third"]) {
      await createComment(key, { ask_id: id, body: `${count}: ${body}` }, agent);
    }
    await expect(card.locator("[data-ask-thread] [data-reply]").last()).toContainText("Third: ");
    await expectSamePlace(page, card, before, `three long replies, seen ${seen}`);
  });
}
