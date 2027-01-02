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
import { inboxPane, openFootConversation, readingView, selectRow } from "./inbox-pane";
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

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

interface Drawn {
  readonly boxTop: number | null;
  readonly documentsBottom: number | null;
  readonly firstReplyTop: number | null;
  readonly footLine: Edges | null;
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

function footOf(card: Locator): Locator {
  return card.locator("[data-held-foot]");
}

async function allReplies(scope: Locator): Promise<void> {
  const replies = scope.locator("[data-ask-thread] [data-reply]");
  await expect(replies.last(), "the last reply").toContainText(QUOTED);
  const earlier = scope.getByRole("button", { name: /^Show \d+ earlier repl/ });
  if (await earlier.isVisible()) await earlier.click();
  await expect(replies).toHaveCount(REPLIES.length);
}

async function repliesAtFoot(card: Locator): Promise<Locator> {
  const foot = footOf(card);
  await openFootConversation(foot);
  await allReplies(foot);
  return foot;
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

async function drawnLines(
  page: Page,
  card: Locator,
  where: "body" | "foot" = "body"
): Promise<Drawn> {
  await nextFrames(page);
  return card.evaluate((frame, at) => {
    const body = frame.querySelector<HTMLElement>("[data-ask-body]");
    const root =
      at === "foot"
        ? frame.querySelector<HTMLElement>("[data-held-foot]")
        : (body?.closest<HTMLElement>("[data-ask-documents]") ?? body);
    if (root === null) throw new Error(`the card draws no ${at}`);
    const column = root.getBoundingClientRect();
    const conversation = root.querySelector("[data-foot-conversation]");
    const measured = new Set<Element>([root]);
    if (conversation !== null) {
      for (let up: Element | null = conversation; up !== null && up !== root; ) {
        measured.add(up);
        up = up.parentElement;
      }
      for (const part of conversation.querySelectorAll("*")) measured.add(part);
    }
    const all = [...(root === body ? [] : [root]), ...root.querySelectorAll<HTMLElement>("*")];
    const outside = (element: Element) =>
      at === "foot"
        ? !measured.has(element)
        : element.closest("[data-held-foot], [data-ask-card-head]") !== null;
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
              : element.matches("[data-held-foot]")
                ? "foot"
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
    const area = root.querySelector("[data-foot-replies]")?.getBoundingClientRect();
    const replies = [...root.querySelectorAll("[data-ask-thread] [data-reply]")].map((reply) =>
      reply.getBoundingClientRect()
    );
    const region =
      root.closest("[data-ask-documents]") ?? root.querySelector("[data-ask-documents]");
    const documents = [...(region?.querySelectorAll("*") ?? [])]
      .map((part) => part.getBoundingClientRect())
      .filter((part) => part.height > 0);
    const line = root.querySelector("[data-foot-line]")?.getBoundingClientRect();
    const view = root.closest("[data-inbox-pane-scroller]")?.getBoundingClientRect();
    const rest =
      at === "foot" && conversation !== null
        ? [...root.querySelectorAll("*")]
            .filter((part) => precedes(conversation, part))
            .map((part) => part.getBoundingClientRect())
            .filter((part) => part.height > 0)
        : [];
    return {
      boxTop: rest.length === 0 ? null : Math.min(...rest.map((part) => part.top)),
      documentsBottom:
        documents.length === 0
          ? null
          : Math.min(
              Math.max(...documents.map((part) => part.bottom)),
              view?.bottom ?? Number.POSITIVE_INFINITY
            ),
      firstReplyTop:
        replies.length === 0
          ? null
          : Math.max(
              Math.min(...replies.map((reply) => reply.top)),
              area?.top ?? Number.NEGATIVE_INFINITY
            ),
      footLine:
        at === "foot" && line !== undefined
          ? { bottom: line.bottom, left: line.left, right: line.right, top: line.top }
          : null,
      lastReplyBottom:
        replies.length === 0
          ? null
          : Math.min(
              Math.max(...replies.map((reply) => reply.bottom)),
              area?.bottom ?? Number.POSITIVE_INFINITY
            ),
      lines,
    };
  }, where);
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
  expect(lower.colour, `${at}: the colour of the line above the replies`).toBe(upper.colour);
  expect(lower.thickness, `${at}: its thickness`).toBe(upper.thickness);
  for (const edge of ["left", "right", "above", "below"] as const) {
    const apart =
      Number.isNaN(lower[edge]) && Number.isNaN(upper[edge])
        ? 0
        : Math.abs(lower[edge] - upper[edge]);
    expect(
      apart,
      `${at}: its ${edge} (${lower[edge]}) against the line above the replies of an approval (${upper[edge]})`
    ).toBeLessThanOrEqual(1);
  }
}

function expectNoLineWhereRepliesStood(drawn: Drawn, at: string): void {
  expect(drawn.lastReplyBottom, `${at}: a reply drawn in the card`).toBeNull();
  expect(
    drawn.lines
      .filter((line) => line.owner === "thread" || line.owner === "documents")
      .map((line) => line.owner),
    `${at}: a line of the thread or of the documents`
  ).toEqual([]);
  expectNoDoubledLine(drawn, at);
}

function expectLineOverReplies(foot: Drawn, at: string): Line {
  const upper = lineOf(foot, "foot");
  expect(upper, `${at}: the foot's line above the replies`).toBeDefined();
  if (upper === undefined) throw new Error(`${at}: no line above the replies`);
  expect(upper.bottom, `${at}: that line stands above the first reply`).toBeLessThanOrEqual(
    foot.firstReplyTop ?? Number.NEGATIVE_INFINITY
  );
  return upper;
}

function expectFoldingLine(foot: Drawn, at: string): Edges {
  const upper = lineOf(foot, "foot");
  expect(upper, `${at}: the foot's line`).toBeDefined();
  if (upper === undefined) throw new Error(`${at}: the foot draws no line`);
  const line = foot.footLine;
  expect(line, `${at}: the line that opens and folds the replies`).not.toBeNull();
  if (line === null) throw new Error(`${at}: no line opens and folds the replies`);
  expect(line.bottom, `${at}: that line stands above the reply box`).toBeLessThanOrEqual(
    foot.boxTop ?? Number.NEGATIVE_INFINITY
  );
  for (const edge of ["left", "right"] as const) {
    expect(
      Math.abs(line[edge] - upper[edge]),
      `${at}: its ${edge} (${line[edge]}) against the foot's line above it (${upper[edge]})`
    ).toBeLessThanOrEqual(1);
  }
  expectNoDoubledLine(foot, at);
  return line;
}

function expectRepliesThenFoldingLine(foot: Drawn, at: string): Edges {
  expectLineOverReplies(foot, at);
  const line = expectFoldingLine(foot, at);
  expect(
    line.top,
    `${at}: the line that folds them stands below the last reply`
  ).toBeGreaterThanOrEqual(foot.lastReplyBottom ?? Number.POSITIVE_INFINITY);
  expectNoLineAfterReplies(foot, at);
  return line;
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
test("in the Inbox an approval's documents draw no line where its replies stood, its replies open at the foot between the foot's line and the line that folds them at 390, 1024 and 1440 px, light and dark, and Tab and Shift+Tab still cross from the documents to the replies", async ({
  page,
}) => {
  const { id } = await seedApproval("LDG", { documents: 2, replies: REPLIES });
  for (const width of WIDTHS) {
    const card = await openInInbox(page, width, id);
    await documentDrawn(card, true);
    const foot = await repliesAtFoot(card);
    for (const scheme of SCHEMES) {
      await page.emulateMedia({ colorScheme: scheme });
      const at = `${width} px, ${scheme}`;
      const drawn = await drawnLines(page, card);
      const held = await drawnLines(page, card, "foot");
      console.log(`LINES ${at} ${JSON.stringify({ card: drawn, foot: held })}`);
      expectNoLineWhereRepliesStood(drawn, at);
      expectRepliesThenFoldingLine(held, at);
    }
    await page.emulateMedia({ colorScheme: "light" });

    const documents = card.locator("[data-ask-documents]");
    const replies = foot.locator("[data-foot-replies]");
    const inDocuments = await tabbables(documents);
    expect(inDocuments, `${width} px: a control in the documents`).toBeGreaterThan(0);
    const last = documents.locator(`[data-test-tabbable="${inDocuments - 1}"]`);
    expect(await tabbables(replies), `${width} px: a control in the replies`).toBeGreaterThan(0);
    const first = replies.locator('[data-test-tabbable="0"]');
    await last.focus();
    await page.keyboard.press("Tab");
    await expect(first, `${width} px: Tab from the documents' last control`).toBeFocused();
    const ring = await ringTop(page);
    const upper = lineOf(await drawnLines(page, card, "foot"), "foot");
    console.log(`FOCUS ${width} ${JSON.stringify({ line: upper, ring })}`);
    expect(
      ring.top,
      `${width} px: the focus ring of ${ring.name} stands clear below the foot's line`
    ).toBeGreaterThanOrEqual(upper?.bottom ?? Number.POSITIVE_INFINITY);
    await page.keyboard.press("Shift+Tab");
    await expect(last, `${width} px: Shift+Tab back to the documents' last control`).toBeFocused();
  }
});

// SLOW(>=2s): one approval of two documents with three replies, its card read in the phone's reading view, light and dark.
test("on a phone an approval's documents draw no line where its replies stood, and its replies open at the foot between the foot's line and the line that folds them, light and dark @phone @phone-only", async ({
  page,
}) => {
  const { id } = await seedApproval("LDP", { documents: 2, replies: REPLIES });
  const card = await openInInbox(page, null, id);
  await documentDrawn(card, true);
  await repliesAtFoot(card);
  for (const scheme of SCHEMES) {
    await page.emulateMedia({ colorScheme: scheme });
    const at = `phone, ${scheme}`;
    const drawn = await drawnLines(page, card);
    const held = await drawnLines(page, card, "foot");
    console.log(`LINES ${at} ${JSON.stringify({ card: drawn, foot: held })}`);
    expectNoLineWhereRepliesStood(drawn, at);
    expectRepliesThenFoldingLine(held, at);
  }
});

// SLOW(>=2s): one approval of two documents with three replies, its thread read in the issue's Threads tab at three widths, light and dark.
test("in an issue's Threads tab an approval's card draws no documents, its line above the replies, and no line after them at 390, 1024 and 1440 px, light and dark", async ({
  page,
}) => {
  const { id, key } = await seedApproval("LDT", { documents: 2, replies: REPLIES });
  for (const width of WIDTHS) {
    const card = await openInThreads(page, width, key, id);
    await repliesAtFoot(card);
    await expect(card.locator("[data-ask-documents]"), `${width} px: documents`).toHaveCount(0);
    for (const scheme of SCHEMES) {
      await page.emulateMedia({ colorScheme: scheme });
      const at = `${width} px, ${scheme}, Threads`;
      const drawn = await drawnLines(page, card);
      const held = await drawnLines(page, card, "foot");
      console.log(`LINES ${at} ${JSON.stringify({ card: drawn, foot: held })}`);
      expectNoLineWhereRepliesStood(drawn, at);
      expectLineOverReplies(held, at);
      expectNoLineAfterReplies(held, at);
    }
    await page.emulateMedia({ colorScheme: "light" });
  }
});

// SLOW(>=2s): five approvals, a question and a decision seeded, each card read in the Inbox at 1440 px.
test("at 1440 px the foot draws a line over the replies and none after them, and the card none where they stood: one reply that ends in a quote over one document, folded replies, no reply, an own unsent reply, a question and a decision whose document comes first", async ({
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
  await openFootConversation(footOf(one));
  await expect(footOf(one).locator("[data-ask-thread] blockquote")).toBeVisible();
  const oneDrawn = await drawnLines(page, one);
  const oneFoot = await drawnLines(page, one, "foot");
  console.log(
    `LINES one reply that ends in a quote ${JSON.stringify({ card: oneDrawn, foot: oneFoot })}`
  );
  const upper = lineOf(oneFoot, "foot");
  expect(upper, "one reply: the line above the replies").toBeDefined();
  if (upper === undefined) throw new Error("one reply: no line above the replies");

  const fold = await openInInbox(page, 1440, folded.id);
  await documentDrawn(fold, true);
  await openFootConversation(footOf(fold));
  const earlier = footOf(fold).getByRole("button", {
    exact: true,
    name: "Show 2 earlier replies",
  });
  await expect(earlier).toBeVisible();
  const foldDrawn = await drawnLines(page, fold);
  const foldFoot = await drawnLines(page, fold, "foot");
  console.log(`LINES folded ${JSON.stringify({ card: foldDrawn, foot: foldFoot })}`);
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
    const held = await drawnLines(page, card, "foot");
    console.log(`LINES ${what} ${JSON.stringify({ card: drawn, foot: held })}`);
    expect(
      drawn.lines.filter((line) => line.owner === "thread" || line.owner === "documents"),
      `${what}: a line of the thread or of the documents`
    ).toEqual([]);
    expectNoDoubledLine(drawn, what);
    await expect(
      footOf(card).locator("[data-foot-line]"),
      `${what}: a line that folds replies`
    ).toHaveCount(0);
    expectNoDoubledLine(held, `${what}, at the foot`);
  }

  const asked = await openInInbox(page, 1440, question.id);
  await openFootConversation(footOf(asked));
  await expect(footOf(asked).locator("[data-ask-thread] [data-reply]")).toHaveCount(2);
  const askedDrawn = await drawnLines(page, asked);
  const askedFoot = await drawnLines(page, asked, "foot");
  console.log(`LINES question ${JSON.stringify({ card: askedDrawn, foot: askedFoot })}`);
  expectNoLineWhereRepliesStood(askedDrawn, "a question");
  expectLineOverReplies(askedFoot, "a question");
  expectNoLineAfterReplies(askedFoot, "a question");

  const decided = await openInInbox(page, 1440, decision);
  await openFootConversation(footOf(decided));
  await expect(footOf(decided).locator("[data-ask-thread] [data-reply]")).toHaveCount(2);
  await expect(
    decided.locator("[data-ask-documents]").getByRole("heading", { level: 1, name: SPEC_HEADING })
  ).toBeVisible();
  const decidedDrawn = await drawnLines(page, decided);
  const decidedFoot = await drawnLines(page, decided, "foot");
  console.log(`LINES decision ${JSON.stringify({ card: decidedDrawn, foot: decidedFoot })}`);
  expectNoLineWhereRepliesStood(decidedDrawn, "a decision");
  const decisionLine = expectLineOverReplies(decidedFoot, "a decision");
  expect(
    decisionLine.top,
    "a decision: the line stands below its document as the column draws it"
  ).toBeGreaterThanOrEqual(decidedDrawn.documentsBottom ?? Number.POSITIVE_INFINITY);
  expectSameLine(upper, decisionLine, "a decision whose document comes first");
  expectNoLineAfterReplies(decidedFoot, "a decision");

  expectNoLineWhereRepliesStood(oneDrawn, "one reply that ends in a quote");
  expectRepliesThenFoldingLine(oneFoot, "one reply that ends in a quote");
  expectNoLineWhereRepliesStood(foldDrawn, "folded replies");
  const foldLine = expectRepliesThenFoldingLine(foldFoot, "folded replies");
  expect(earlierTop, "the fold stands above the line").toBeLessThan(foldLine.top);
});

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
  const middle = await scroller.evaluate((column) => {
    const box = column.getBoundingClientRect();
    return box.top + box.height / 2;
  });
  const reading = () =>
    settledValue("the paragraph in the middle of the card", () =>
      scroller.evaluate((column, eye) => {
        const paragraph = [...column.querySelectorAll("[data-ask-documents] p")].find(
          (words) => words.getBoundingClientRect().bottom > eye
        );
        if (paragraph === undefined) throw new Error("no paragraph in the middle of the card");
        return { text: paragraph.textContent, top: paragraph.getBoundingClientRect().top };
      }, middle)
    );
  const before = await reading();
  expect(before.text, "the person reads a step of the document").toMatch(/^Step \d+\. /);
  const expectSamePlace = async (at: string) => {
    const now = await reading();
    console.log(`READING ${at} ${JSON.stringify({ before, middle, now })}`);
    expect(now.text, `${at}: the paragraph the person reads`).toBe(before.text);
    expect(
      Math.abs(now.top - before.top),
      `${at}: how far that paragraph moved`
    ).toBeLessThanOrEqual(1);
    const drawn = await drawnLines(page, card);
    const held = await drawnLines(page, card, "foot");
    console.log(`LINES ${at} ${JSON.stringify({ card: drawn, foot: held })}`);
    expectNoLineWhereRepliesStood(drawn, at);
    expectFoldingLine(held, at);
  };

  const foot = footOf(card);
  const reply = await createComment(key, { ask_id: id, body: REPLIES[0].body }, agent);
  await expect(foot, "the first reply at the foot").toContainText(REPLIES[0].body);
  await expectSamePlace("the first reply");

  await deleteComment(reply.id, agent);
  await expect(foot, "the reply deleted at the foot").not.toContainText(REPLIES[0].body);
  await expectSamePlace("the reply deleted");
});
