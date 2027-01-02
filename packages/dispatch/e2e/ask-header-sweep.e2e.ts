/** @stack real
 *  Every state a header is swept in is one the server derives from the row's own seeded writes -
 *  the agent's turn the reader's reply hands back, the decision blocks' asks indexed out of the
 *  spec, and the ask a closed issue's close resolves - and the margin card's and the decision
 *  block's headers are drawn inside the live document, whose Yjs socket no recording replays. */
import {
  type Browser,
  type BrowserContextOptions,
  expect,
  type Locator,
  type Page,
  test,
} from "@playwright/test";
import {
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
} from "../web/src/features/margin/margin-width";
import { expectAgentNamed } from "./agent-name";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  declineAsk,
  getAsk,
  mintAgentToken,
  patchIssue,
  resolveAsk,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import type { Drawn } from "./ask-header-geometry";
import {
  expectNarrowCard,
  holdsAt,
  NARROWEST,
  readAtHostWidth,
  type Sweep,
  WIDEST,
} from "./ask-header-reader";
import {
  ASK_BODY_WIDE,
  answeredBlockLayout,
  asker,
  BYLINE,
  CARD_HEADER,
  DEFAULT_FONT,
  FRAME_HEAD,
  planner,
  READING_STRIP,
  READING_VIEW_HEAD,
  resetToPlanner,
} from "./ask-header-rows";
import { expectRootFont } from "./default-font";
import { documentEditor, indexedBlockAsk, marginCard, setSheet } from "./editor";
import { changeItems } from "./hand-written-rows";
import { askCard, DONE, pressChangeAnswer } from "./inbox-pane";
import { marginResizeHandle } from "./issue-page";
import { openView } from "./issue-views";
import { isPhone } from "./reading-pane";
import { asUser } from "./users";

test.beforeEach(resetToPlanner);

const NARROW_WIDTHS = [NARROWEST] as const;

async function holdsNarrow(headers: readonly Sweep[]): Promise<void> {
  for (const { header, drawn, what } of headers) {
    await holdsAt(header, drawn, NARROW_WIDTHS, what);
  }
}

function recordHeader(options: { anchored: boolean; notched: boolean }): Drawn {
  return {
    fields: {
      asker: "[data-ask-record-row] [data-agent-name]",
      copy: "[data-copy-ref] button",
      label: "[data-ask-state-label]",
      time: "[data-ask-record-row] time",
      ...(options.notched ? { urgency: "[data-ask-urgency-notch]" } : {}),
      ...(options.anchored ? { anchor: ":scope > [data-ask-anchor] > blockquote" } : {}),
    },
    row: "[data-ask-record-row]",
  };
}

async function seedAsks() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes. The owner signs the release.\n",
    title: "Header sweep",
  });
  const anchored = (quote: string) => ({ artifact: "spec", quote });
  const yours = await createAsk(
    issue.key,
    {
      anchor: anchored("replays the ledger"),
      question: "Does a cold start replay the ledger?",
      urgency: "blocking",
    },
    asker
  );
  const theirs = await createAsk(
    issue.key,
    { anchor: anchored("cold start"), question: "Which mirror keeps the budget?", urgency: "high" },
    asker
  );
  await createComment(issue.key, { ask_id: theirs.id, body: "Which mirror do you mean?" });
  await expect
    .poll(() => getAsk(theirs.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({ ask: { waiting_on: "agent" } });
  const answered = await createAsk(
    issue.key,
    { anchor: anchored("the budget holds"), question: "Does the budget hold?", urgency: "high" },
    asker
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "It holds." });
  const resolved = await createAsk(
    issue.key,
    { anchor: anchored("the window closes"), question: "Should the window close?" },
    asker
  );
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Decided elsewhere." });
  const retracted = await createAsk(
    issue.key,
    { anchor: anchored("The mirror"), question: "Is the mirror the ledger?" },
    asker
  );
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, asker);
  const declined = await createAsk(
    issue.key,
    { anchor: anchored("The owner signs"), question: "Who signs the release?" },
    asker
  );
  await declineAsk(declined.id, { note: "Ask the release owner." });
  return { answered, declined, issue, resolved, retracted, theirs, yours };
}

async function seedCopyPlaces() {
  const asks = await seedAsks();
  const open = await createIssue({ project: "CORE", spec: BLOCKS, title: "Open blocks" }, asker);
  await indexedBlockAsk(open.key, "yours");
  const closed = await createIssue(
    { project: "CORE", spec: BLOCKS, title: "Closed blocks" },
    asker
  );
  const closedAnswered = await indexedBlockAsk(closed.key, "answered");
  await answerAsk(closedAnswered.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Ship it.",
  });
  await patchIssue(closed.key, { status: "done" });
  return { ...asks, closed, open };
}

const heldNames = new Set<() => void>();

function letNamesCome(): void {
  for (const release of heldNames) release();
}

async function alicePage(browser: Browser, options: BrowserContextOptions = {}) {
  const alice = await asUser(browser, "alice", options);
  const page = await alice.newPage();
  await page.clock.setFixedTime(Date.now() + 59 * 60_000);
  await page.route(
    (url) => url.pathname === "/api/v1/agents/states",
    async (route) => {
      const held = Promise.withResolvers<void>();
      heldNames.add(held.resolve);
      const timer = setTimeout(held.resolve, 4_000);
      await held.promise;
      clearTimeout(timer);
      heldNames.delete(held.resolve);
      await route.continue().catch(() => undefined);
    }
  );
  return { alice, page };
}

async function loadedAnsweredBlock(page: Page): Promise<Locator> {
  const block = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
  await expect(block.locator("[data-dispatch-ask-answered]")).toBeVisible();
  await expect(block.locator("[data-dispatch-ask-asked] > [title]")).toBeVisible();
  return block;
}

async function changing(host: Locator): Promise<Locator> {
  await host.getByRole("button", { name: "Change answer" }).click();
  await expect(host.getByRole("button", { name: "Save answer" })).toBeVisible();
  return host.locator("[data-ask-header]").first();
}

async function frameHead(card: Locator, issueKey: string, what: string): Promise<Drawn> {
  if (!isPhone(card.page())) return FRAME_HEAD;
  const head = card.locator("[data-ask-card-head]").first();
  await expect
    .soft(
      head.locator("[data-ask-head-issue], [data-ask-issue-key], [data-issue-unit]"),
      `${what}: the head draws no issue in the reading view, whose strip draws it`
    )
    .toHaveCount(0);
  const strip = card
    .locator("xpath=ancestor::*[@data-inbox-reading-row][1]")
    .locator("[data-inbox-reading-bar]");
  await expect(strip, `${what}: the reading view's strip`).toBeVisible();
  await expect
    .soft(
      strip.locator("[data-inbox-reading-title] a"),
      `${what}: the reading view's strip names the card's issue`
    )
    .toHaveAccessibleName(new RegExp(`^${issueKey} `));
  expect
    .soft(
      (await readAtHostWidth(strip, READING_STRIP)).failures,
      `${what}: the reading view's strip`
    )
    .toEqual([]);
  return READING_VIEW_HEAD;
}

async function cardHoldsNarrow(
  card: Locator,
  issueKey: string,
  what: string,
  without: readonly string[] = []
): Promise<void> {
  const head = card.locator("[data-ask-card-head]").first();
  if (!without.includes("priority")) {
    await expect(
      head.locator("[data-ask-head-priority]"),
      `${what}: the head's priority`
    ).toBeVisible();
  }
  const drawn = await frameHead(card, issueKey, what);
  const fields = Object.entries(drawn.fields).filter(([name]) => !without.includes(name));
  await holdsAt(
    head,
    { ...drawn, fields: Object.fromEntries(fields) },
    NARROW_WIDTHS,
    `${what}'s head`
  );
  await holdsAt(
    card.locator("[data-ask-byline]").first(),
    BYLINE,
    NARROW_WIDTHS,
    `${what}'s byline`
  );
}

async function clearsQuestion(card: Locator, widths: readonly number[], what: string) {
  const body = card.locator("[data-ask-body]").first();
  await expect(body.locator("[data-ask-byline]")).toBeVisible();
  await expect(body.locator("[data-ask-card-words]")).toBeVisible();
  const readings = await body.evaluate(async (node, widths) => {
    const root = node as HTMLElement;
    const style = root.getAttribute("style");
    const clock = Reflect.get(window, "__pwClock") as
      | {
          builtins?: {
            requestAnimationFrame?: typeof requestAnimationFrame;
            setTimeout?: typeof setTimeout;
          };
        }
      | undefined;
    const frame = clock?.builtins?.requestAnimationFrame ?? requestAnimationFrame.bind(window);
    const later = clock?.builtins?.setTimeout ?? setTimeout.bind(window);
    const read: { gap: number; taken: number; width: number; whole: number }[] = [];
    try {
      for (const width of widths) {
        root.style.width = `${width}px`;
        root.style.maxWidth = "none";
        root.style.minWidth = "0px";
        root.style.flex = "none";
        const drawn = Promise.withResolvers<void>();
        frame(() => later(drawn.resolve, 0));
        await drawn.promise;
        const byline = root.querySelector("[data-ask-byline]")?.getBoundingClientRect();
        const words = root.querySelector("[data-ask-card-words]")?.getBoundingClientRect();
        read.push({
          gap: words === undefined || byline === undefined ? -1 : words.top - byline.bottom,
          taken: words?.width ?? 0,
          width,
          whole: root.getBoundingClientRect().width,
        });
      }
    } finally {
      if (style === null) root.removeAttribute("style");
      else root.setAttribute("style", style);
    }
    return read;
  }, widths);
  for (const { gap, taken, whole, width } of readings) {
    expect
      .soft(gap, `${what} at ${width} px: the byline's foot stands under the question's top`)
      .toBeGreaterThanOrEqual(-0.5);
    expect
      .soft(
        Math.abs(taken - whole),
        `${what} at ${width} px: the question takes ${taken} of ${whole} px`
      )
      .toBeLessThanOrEqual(1);
  }
}

test("the Inbox card's narrow header holds its layout, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto("/");
    for (const [state, ask] of [
      ["waiting on you", yours],
      ["an agent's turn", theirs],
    ] as const) {
      const card = await askCard(page, ask.id);
      await cardHoldsNarrow(card, issue.key, `the Inbox card, ${state}`);
    }
    await page.goto(DONE);
    const card = await pressChangeAnswer(page, answered.id);
    await expect(card.getByRole("button", { name: "Save answer" })).toBeVisible();
    const what = "the Inbox card, answered, while the answer changes";
    await cardHoldsNarrow(card, issue.key, what, ["urgency"]);
    const live = card
      .locator("[data-ask-byline] [data-byline-name]")
      .getByRole("link", { exact: true, name: planner.title });
    await expect(live, `${what}: the byline's live link`).toBeVisible();
    await expect(live).toHaveAttribute("href", /^\/agents\/[^/]+\/live$/);
  } finally {
    await alice.close();
  }
});

const LONG_QUESTION =
  "The mirror replays the ledger on every cold start, and the replay takes about forty minutes on the largest shard. The budget holds until the window closes, but a second replay inside the same window would overrun it. Should the mirror skip the replay when the ledger has not changed since its last snapshot, or replay it anyway and move the window?";

test("an open ask's narrow header clears a long question, for a person and a token-backed agent @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long header end" });
  const token = await mintAgentToken("ask-header-sweep", "alice");
  const owned = await createAsk(issue.key, { question: LONG_QUESTION }, { ...asker, token });
  const person = await createAsk(issue.key, { question: LONG_QUESTION }, { login: "bob" });
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto("/");
    const ownedCard = await askCard(page, owned.id);
    const ownedName = ownedCard.locator("[data-ask-byline] [data-byline-name]");
    await expect(
      ownedCard.locator("[data-ask-card-head] [data-ask-more-menu]").getByText("Copy ID", {
        exact: true,
      })
    ).toHaveCount(1);
    await expect(ownedName).toContainText(`${planner.title} (for alice)`);
    const shown = await ownedName.evaluate((element) => {
      const part = element.querySelector<HTMLElement>("[data-agent-attribution]");
      const before = part?.previousElementSibling ?? null;
      if (part === null || before === null) return null;
      const walk = document.createTreeWalker(part, NodeFilter.SHOW_TEXT);
      const node = walk.nextNode();
      const at = (node?.textContent ?? "").indexOf("(");
      if (node === null || at < 0) return null;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + 1);
      return {
        gap: range.getBoundingClientRect().left - before.getBoundingClientRect().right,
        text: (element as HTMLElement).innerText,
      };
    });
    expect(shown, "the card draws the name and the part after it").not.toBeNull();
    expect(
      shown?.gap ?? 0,
      `the card draws no space before "(for alice)": ${JSON.stringify(shown?.text)}`
    ).toBeGreaterThan(1);
    const live = ownedName.getByRole("link", { name: planner.title, exact: true });
    await expect(live).toBeVisible();
    await expect(live).toHaveAttribute("href", /^\/agents\/[^/]+\/live$/);
    const ownedWhat = "the Inbox card, a long question asked by a long-named agent";
    await cardHoldsNarrow(ownedCard, issue.key, ownedWhat);
    await clearsQuestion(ownedCard, NARROW_WIDTHS, ownedWhat);

    const personCard = await askCard(page, person.id);
    await expect(personCard.locator("[data-ask-byline] [data-byline-name]")).toHaveText("bob");
    const personWhat = "the Inbox card, a long question asked by a person";
    await cardHoldsNarrow(personCard, issue.key, personWhat);
    await clearsQuestion(personCard, NARROW_WIDTHS, personWhat);
  } finally {
    await alice.close();
  }
});

test("the compact card's narrow header holds its layout, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    const changingHeader = await changing(page.locator(`[data-turn="ask:${answered.id}"]`));
    await holdsNarrow([
      ...(
        [
          ["waiting on you", yours],
          ["an agent's turn", theirs],
        ] as const
      ).map(([state, ask]) => ({
        drawn: CARD_HEADER,
        header: page.locator(`[data-turn="ask:${ask.id}"] [data-ask-header]`).first(),
        what: `the compact card, ${state}`,
      })),
      {
        drawn: CARD_HEADER,
        header: changingHeader,
        what: "the compact card, answered, while the answer changes",
      },
    ]);
  } finally {
    await alice.close();
  }
});

test("the margin card's narrow header holds its layout, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}, testInfo) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    await setSheet(page, testInfo.project.name, true);
    const changingHeader = await changing(marginCard(page, answered.id));
    await holdsNarrow([
      ...(
        [
          ["waiting on you", yours],
          ["an agent's turn", theirs],
        ] as const
      ).map(([state, ask]) => ({
        drawn: CARD_HEADER,
        header: marginCard(page, ask.id).locator("[data-ask-header]").first(),
        what: `the margin card, ${state}`,
      })),
      {
        drawn: CARD_HEADER,
        header: changingHeader,
        what: "the margin card, answered, while the answer changes",
      },
    ]);
  } finally {
    await alice.close();
  }
});

test("narrowing the review margin to its minimum and widening it keeps the headers readable", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes.\n",
    title: "Narrowed margin",
  });
  const agent = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "replays the ledger" }, question: "Who replays it?" },
    asker
  );
  await changeItems(
    `update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`
  );
  const person = await createAsk(issue.key, {
    anchor: { artifact: "spec", quote: "the budget holds" },
    question: "Which budget?",
  });
  await changeItems(
    `update asks set created_at = now() - interval '45 minutes' where id = '${person.id}'`
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    await expectRootFont(page, DEFAULT_FONT);
    const handle = marginResizeHandle(page);
    await expect(handle).toHaveAttribute("aria-valuenow", String(DEFAULT_MARGIN_WIDTH));
    const personHeader = marginCard(page, person.id).locator("[data-ask-header]").first();
    const agentHeader = marginCard(page, agent.id).locator("[data-ask-header]").first();
    await expect(personHeader.locator("[data-ask-asker-name]")).toHaveText("alice");
    await expect(agentHeader.locator("[data-ask-card-asked] button[aria-expanded]")).toBeVisible();
    await expect(
      agentHeader.locator('[data-ask-card-asked] a[aria-label^="Open live conversation"]')
    ).toBeVisible();
    const headers = [
      {
        drawn: PERSON_CARD,
        header: personHeader,
        who: "a person",
      },
      { drawn: CARD_HEADER, header: agentHeader, who: "an agent" },
    ] as const;

    let width = DEFAULT_MARGIN_WIDTH;
    for (const [column, key] of [
      [MIN_MARGIN_WIDTH, "ArrowRight"],
      [MIN_MARGIN_WIDTH + 14 * MARGIN_WIDTH_STEP, "ArrowLeft"],
    ] as const) {
      while (width !== column) {
        width =
          key === "ArrowRight"
            ? Math.max(width - MARGIN_WIDTH_STEP, column)
            : Math.min(width + MARGIN_WIDTH_STEP, column);
        await handle.press(key);
        await expect(handle).toHaveAttribute("aria-valuenow", String(width));
      }
      for (const { drawn, header, who } of headers) {
        const what = `the margin card asked by ${who}, at a ${column} px column`;
        const reading = await readAtHostWidth(header, drawn);
        expect.soft(reading.failures, what).toEqual([]);
        if (reading.width < ASK_BODY_WIDE) expectNarrowCard(reading, what);
      }
    }
  } finally {
    await alice.close();
  }
});

const CARDED_BLOCK: Drawn = {
  fields: { decision: "strong", urgency: "[data-dispatch-ask-pill]" },
  lines: [[0, 1, 1]],
  row: "header",
};

const BLOCKS =
  'Intro.\n\n:::ask{#yours urgency="blocking" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n\n:::ask{#theirs urgency="high" multiple="false" state="open"}\nWhich mirror?\n\n- Left\n- Right\n:::\n\n:::ask{#answered urgency="high" multiple="false" state="open"}\nShip it?\n\n- Ship\n- Hold\n:::\n\n:::ask{#declined urgency="high" multiple="false" state="open"}\nWho signs?\n\n- Owner\n- Planner\n:::\n';

test("a decision block's narrow headers hold their layout, open, answered, declined and resolved, and on a closed issue @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const open = await createIssue({ project: "CORE", spec: BLOCKS, title: "Open blocks" }, asker);
  const theirs = await indexedBlockAsk(open.key, "theirs");
  await createComment(open.key, { ask_id: theirs.id, body: "Which mirror do you mean?" });
  const answered = await indexedBlockAsk(open.key, "answered");
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"], text: "Ship it." });
  const declined = await indexedBlockAsk(open.key, "declined");
  await declineAsk(declined.id, { note: "Ask the release owner." });
  const closed = await createIssue(
    { project: "CORE", spec: BLOCKS, title: "Closed blocks" },
    asker
  );
  const closedAnswered = await indexedBlockAsk(closed.key, "answered");
  await answerAsk(closedAnswered.id, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "Ship it.",
  });
  await indexedBlockAsk(closed.key, "yours");
  await patchIssue(closed.key, { status: "done" });
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${open.key}`);
    const openSweeps: Sweep[] = [];
    for (const [id, state, hosted] of [
      ["yours", "waiting on you", "card"],
      ["theirs", "an agent's turn", "card"],
      ["answered", "answered", "record"],
      ["declined", "declined", "record"],
    ] as const) {
      const block = documentEditor(page).locator(`[data-dispatch-ask-block="${id}"]`);
      await expectHosted(block);
      openSweeps.push(
        {
          drawn: CARDED_BLOCK,
          header: block.locator("header[data-ask-header]"),
          what: `the block's header, ${state}`,
        },
        {
          drawn:
            hosted === "card" ? CARD_HEADER : recordHeader({ anchored: false, notched: false }),
          header: block.locator("article [data-ask-header]").first(),
          what: `the block's ${hosted}, ${state}`,
        }
      );
    }
    await holdsNarrow(openSweeps);

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = await loadedAnsweredBlock(page);
    const resolvedBlock = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expect(resolvedBlock.getByTestId("ask-resolution-badge")).toBeVisible();
    await holdsNarrow([
      {
        drawn: await answeredBlockLayout(page),
        header: answeredBlock.locator("header[data-ask-header]"),
        what: "a closed issue's answered block",
      },
      {
        drawn: CARDED_BLOCK,
        header: resolvedBlock.locator("header[data-ask-header]"),
        what: "a closed issue's resolved block's header",
      },
      {
        drawn: recordHeader({ anchored: false, notched: false }),
        header: resolvedBlock.locator("article [data-ask-header]").first(),
        what: "a closed issue's resolved block's record",
      },
    ]);
  } finally {
    await alice.close();
  }
});

test("answered, resolved, retracted and declined records keep their narrow headers readable @phone", async ({
  browser,
}) => {
  const { answered, declined, issue, resolved, retracted } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask, notched, label] of [
      ["answered", answered, true, "Answered"],
      ["resolved", resolved, false, "Resolved"],
      ["retracted", retracted, false, "Retracted"],
      ["declined", declined, false, "Declined"],
    ] as const) {
      const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
      await expect(turn.locator("[data-ask-state-label]")).toHaveText(label);
      await holdsAt(
        turn.locator("[data-ask-header]").first(),
        recordHeader({ anchored: true, notched }),
        NARROW_WIDTHS,
        `the ${state} record`
      );
    }
  } finally {
    await alice.close();
  }
});

async function failCopies(page: Page): Promise<void> {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: () => Promise.reject(new Error("refused")) },
    });
    document.execCommand = () => false;
  });
}

const FAILED_COPY = '[data-copy-status="failed"]';

function expectPlannerNamed(header: Locator, what: string): Promise<void> {
  return expectAgentNamed(header, planner.session_id, planner.title, `${what}: the asker's name`);
}

async function namesAnswer(header: Locator, drawn: Drawn, what: string): Promise<void> {
  if (drawn === PERSON_CARD) return;
  const name = header.locator("[data-agent-name]").first();
  const was = (await name.textContent()) ?? "";
  letNamesCome();
  await expect(name, `CONTROL ${what}`).toContainText(planner.title);
  console.log(`CONTROL ${what}: measured with "${was}"`);
}

async function holdsFailedCopy(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  await expectPlannerNamed(header, what);
  const before = await holdsAt(header, drawn, widths, `${what}, before its copy`);
  await namesAnswer(header, drawn, what);
  await header.locator("[data-copy-ref] button").first().click();
  const words = header.locator(FAILED_COPY);
  await expect(words).toContainText("Copy failed");
  const after = await holdsAt(
    header,
    { ...drawn, alone: FAILED_COPY },
    widths,
    `${what}, its copy failed`
  );
  for (const [index, width] of widths.entries()) {
    const ahead = before[index];
    const behind = after[index];
    for (const name of ["label", "copy"]) {
      const was = ahead?.fields[name]?.span;
      const is = behind?.fields[name]?.span;
      expect
        .soft(
          ahead === undefined || behind === undefined || was == null || is == null
            ? Number.POSITIVE_INFINITY
            : Math.max(
                Math.abs(is.left - behind.head.left - (was.left - ahead.head.left)),
                Math.abs(is.top - behind.head.top - (was.top - ahead.head.top))
              ),
          `${what} at ${width} px: the ${name} stands where it stood before the copy`
        )
        .toBeLessThanOrEqual(1);
    }
  }
  const reference = await header.getAttribute("data-ask-copy");
  expect(reference, `${what}: the header's reference`).not.toBeNull();
  const code = words.locator("code");
  await expect(code).toHaveText(reference ?? "");
  expect(
    await code.evaluate((node) => getComputedStyle(node).userSelect),
    `${what}: the reference is text a reader selects`
  ).not.toBe("none");
}

type PartBoxes = Record<string, { height: number; left: number; top: number; width: number }>;

function headParts(head: Locator, drawn: Drawn): Promise<PartBoxes> {
  return head.evaluate((band, fields) => {
    const lines =
      getComputedStyle(band).display === "contents"
        ? [...band.children]
            .map((line) => line.getBoundingClientRect())
            .filter((rect) => rect.width > 0 || rect.height > 0)
        : [band.getBoundingClientRect()];
    if (lines.length === 0) throw new Error("the head band draws no line");
    const own = {
      left: Math.min(...lines.map((line) => line.left)),
      top: Math.min(...lines.map((line) => line.top)),
    };
    const read: PartBoxes = {
      band: {
        height: Math.max(...lines.map((line) => line.bottom)) - own.top,
        left: 0,
        top: 0,
        width: Math.max(...lines.map((line) => line.right)) - own.left,
      },
    };
    for (const [name, selector] of Object.entries(fields)) {
      const part = band.querySelector(selector);
      if (part === null) continue;
      const box = part.getBoundingClientRect();
      read[name] = {
        height: box.height,
        left: box.left - own.left,
        top: box.top - own.top,
        width: box.width,
      };
    }
    return read;
  }, drawn.fields);
}

function expectSameBoxes(is: PartBoxes, was: PartBoxes, what: string): void {
  expect(Object.keys(is).sort(), `${what}: the parts drawn`).toEqual(Object.keys(was).sort());
  for (const [name, from] of Object.entries(was)) {
    const to = is[name];
    expect
      .soft(
        to === undefined
          ? Number.POSITIVE_INFINITY
          : Math.max(
              Math.abs(to.left - from.left),
              Math.abs(to.top - from.top),
              Math.abs(to.width - from.width),
              Math.abs(to.height - from.height)
            ),
        `${what}: the ${name} stands where it stood before the copy`
      )
      .toBeLessThanOrEqual(1);
  }
}

async function openMore(card: Locator): Promise<Locator> {
  const head = card.locator("[data-ask-card-head]").first();
  await head.locator("[data-ask-more]").click();
  const menu = head.locator("[data-ask-more-menu]");
  await expect(menu).toBeVisible();
  return menu;
}

async function holdsFailedCopyInMore(card: Locator, issueKey: string, what: string): Promise<void> {
  const head = card.locator("[data-ask-card-head]").first();
  const drawn = await frameHead(card, issueKey, what);
  await holdsAt(head, drawn, [NARROWEST, WIDEST], `${what}'s head, before its copy`);
  const before = await headParts(head, drawn);
  const menu = await openMore(card);
  const copy = menu.locator("[data-copy-ref] button");
  await copy.click();
  const words = menu.locator(FAILED_COPY);
  await expect(words).toContainText("Copy failed");
  expectSameBoxes(await headParts(head, drawn), before, `${what}, its copy failed`);
  const place = await words.evaluate((failure) => {
    const own = failure.getBoundingClientRect();
    const menu = failure.closest("[data-ask-more-menu]");
    const beside: string[] = [];
    for (const item of menu?.querySelectorAll("button, a, [role='menuitem']") ?? []) {
      if (failure.contains(item) || item.contains(failure)) continue;
      const box = item.getBoundingClientRect();
      if (box.width === 0 || box.height === 0) continue;
      if (Math.min(box.bottom, own.bottom) - Math.max(box.top, own.top) > 1) {
        beside.push((item.getAttribute("aria-label") ?? item.textContent ?? "").trim());
      }
    }
    const control = menu?.querySelector("[data-copy-ref] button")?.getBoundingClientRect();
    return { below: control === undefined ? -1 : own.top - control.bottom, beside };
  });
  expect(place.beside, `${what}: what stands beside the failed copy's words`).toEqual([]);
  expect(
    place.below,
    `${what}: the failed copy's words start under the copy control`
  ).toBeGreaterThanOrEqual(-1);
  const reference = await head.getAttribute("data-ask-copy");
  expect(reference, `${what}: the head's reference`).not.toBeNull();
  const code = words.locator("code");
  await expect(code).toHaveText(reference ?? "");
  expect(
    await code.evaluate((node) => getComputedStyle(node).userSelect),
    `${what}: the reference is text a reader selects`
  ).not.toBe("none");
}

async function holdsCopiedInMore(card: Locator, issueKey: string, what: string): Promise<void> {
  const head = card.locator("[data-ask-card-head]").first();
  const drawn = await frameHead(card, issueKey, what);
  const host = await readAtHostWidth(head, drawn);
  expect.soft(host.failures, `${what}'s head, before its copy, at its host's width`).toEqual([]);
  await holdsAt(head, drawn, [NARROWEST, WIDEST], `${what}'s head, before its copy`);
  const before = await headParts(head, drawn);
  const menu = await openMore(card);
  const control = menu.locator("[data-copy-ref] button");
  const boxes = async () => ({
    control: await control.boundingBox(),
    menu: await menu.boundingBox(),
  });
  const was = await boxes();
  await control.click();
  const status = menu.locator('[data-copy-status="copied"]');
  await expect(status).toHaveText("Copied");
  await expect(
    control.locator("[data-copy-mark]"),
    `${what}: the copy control draws its check mark while it says Copied`
  ).toBeVisible();
  const is = await boxes();
  await expect(status, `${what}: its readings were taken while it said Copied`).toHaveCount(1);
  expectSameBoxes(await headParts(head, drawn), before, `${what}, while it says Copied`);
  for (const name of ["control", "menu"] as const) {
    const from = was[name];
    const to = is[name];
    expect
      .soft(
        from === null || to === null
          ? Number.POSITIVE_INFINITY
          : Math.max(
              Math.abs(to.x - from.x),
              Math.abs(to.y - from.y),
              Math.abs(to.width - from.width),
              Math.abs(to.height - from.height)
            ),
        `${what}: the ${name === "control" ? "copy control's box" : "More menu"} while it says Copied`
      )
      .toBeLessThanOrEqual(1);
  }
}

// SLOW(>=2s): seeds ask states and reads copy failures on the Inbox and three issue pages.
test("a failed copy's words stand on a line of their own under the header's first line, inside the header, with the reference selectable, in the Inbox card, the margin card, a decision block and the records @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, resolved, yours } = await seedCopyPlaces();
  const { alice, page } = await alicePage(browser);
  try {
    await failCopies(page);
    await page.goto("/");
    const card = await askCard(page, yours.id);
    await holdsFailedCopyInMore(card, issue.key, "the Inbox card");

    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    await setSheet(page, testInfo.project.name, true);
    await holdsFailedCopy(
      marginCard(page, yours.id).locator("[data-ask-header]").first(),
      CARD_HEADER,
      "the margin card"
    );

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    await holdsFailedCopy(
      block.locator("article [data-ask-header]").first(),
      CARD_HEADER,
      "a decision block's card"
    );

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = await loadedAnsweredBlock(page);
    await holdsFailedCopy(
      answeredBlock.locator("header[data-ask-header]"),
      await answeredBlockLayout(page),
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask, notched] of [
      ["answered", answered, true],
      ["resolved", resolved, false],
    ] as const) {
      await holdsFailedCopy(
        page.locator(`[data-turn="ask:${ask.id}"] [data-ask-header]`).first(),
        recordHeader({ anchored: true, notched }),
        `the ${state} record`
      );
    }
  } finally {
    await alice.close();
  }
});

const PERSON_CARD: Drawn = {
  ...CARD_HEADER,
  fields: Object.fromEntries(
    Object.entries(CARD_HEADER.fields).filter(([name]) => name !== "live link")
  ),
};

async function holdsCopied(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  const read = async (when: string) => {
    const host = await readAtHostWidth(header, drawn);
    expect.soft(host.failures, `${what}, ${when}, at its host's width`).toEqual([]);
    return [host, ...(await holdsAt(header, drawn, widths, `${what}, ${when}`))];
  };
  if (drawn !== PERSON_CARD) await expectPlannerNamed(header, what);
  const before = await read("before its copy");
  await namesAnswer(header, drawn, what);
  await header.locator("[data-copy-ref] button").first().click();
  const status = header.locator('[data-copy-status="copied"]');
  await expect(status).toHaveText("Copied");
  const marked = await header.locator("[data-copy-ref] button [data-copy-mark]").isVisible();
  const after = await read("while it says Copied");
  await expect(status, `${what}: its readings were taken while it said Copied`).toHaveCount(1);
  expect
    .soft(marked, `${what}: the copy control draws its check mark while it says Copied`)
    .toBe(true);
  for (const [index, was] of before.entries()) {
    const is = after[index];
    const at = index === 0 ? "its host's width" : `${widths[index - 1]} px`;
    if (is === undefined) continue;
    expect
      .soft(is.lines, `${what} at ${at}: the lines it draws while it says Copied`)
      .toBe(was.lines);
    expect
      .soft(
        Math.abs(is.head.bottom - is.head.top - (was.head.bottom - was.head.top)),
        `${what} at ${at}: the header's height while it says Copied`
      )
      .toBeLessThanOrEqual(1);
    for (const [name, field] of Object.entries(was.fields)) {
      const from = field.span;
      const to = is.fields[name]?.span;
      expect
        .soft(
          from == null || to == null
            ? Number.POSITIVE_INFINITY
            : Math.max(
                Math.abs(to.left - is.head.left - (from.left - was.head.left)),
                Math.abs(to.top - is.head.top - (from.top - was.head.top)),
                Math.abs(to.right - to.left - (from.right - from.left))
              ),
          `${what} at ${at}: the ${name} stands where it stood before the copy`
        )
        .toBeLessThanOrEqual(1);
    }
  }
}

// SLOW(>=2s): seeds ask states and reads successful copies on the Inbox and three issue pages.
test("a press of the copy control changes no line of the header and moves no part of it, and confirms in the control's own box, in the Inbox card, the margin card, a decision block and the records, for a person and an agent asker @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, resolved, yours } = await seedCopyPlaces();
  const person = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "the release" },
      question: "Who keeps the release notes?",
    },
    { login: "bob" }
  );
  const { alice, page } = await alicePage(
    browser,
    browser.browserType().name() === "chromium"
      ? { permissions: ["clipboard-read", "clipboard-write"] }
      : {}
  );
  try {
    await page.goto("/");
    for (const [who, ask] of [
      ["an agent", yours],
      ["a person", person],
    ] as const) {
      const card = await askCard(page, ask.id);
      await holdsCopiedInMore(card, issue.key, `the Inbox card asked by ${who}`);
    }

    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    await setSheet(page, testInfo.project.name, true);
    for (const [who, ask, drawn] of [
      ["an agent", yours, CARD_HEADER],
      ["a person", person, PERSON_CARD],
    ] as const) {
      await holdsCopied(
        marginCard(page, ask.id).locator("[data-ask-header]").first(),
        drawn,
        `the margin card asked by ${who}`
      );
    }

    await page.goto(`/issues/${open.key}`);
    const block = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expectHosted(block);
    await holdsCopied(
      block.locator("article [data-ask-header]").first(),
      CARD_HEADER,
      "a decision block's card"
    );

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = await loadedAnsweredBlock(page);
    await holdsCopied(
      answeredBlock.locator("header[data-ask-header]"),
      await answeredBlockLayout(page),
      "a closed issue's answered block"
    );

    await page.goto(`/issues/${issue.key}/conversation`);
    for (const [state, ask, notched] of [
      ["answered", answered, true],
      ["resolved", resolved, false],
    ] as const) {
      await holdsCopied(
        page.locator(`[data-turn="ask:${ask.id}"] [data-ask-header]`).first(),
        recordHeader({ anchored: true, notched }),
        `the ${state} record`
      );
    }
  } finally {
    await alice.close();
  }
});

test("the narrowest review margin fits the German time label and keeps the copy control reachable", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start.\n",
    title: "German margin",
  });
  const agent = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "replays the ledger" }, question: "Who replays it?" },
    asker
  );
  await changeItems(
    `update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`
  );
  const alice = await asUser(browser, "alice", { locale: "de-DE" });
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    await expectRootFont(page, DEFAULT_FONT);
    const handle = marginResizeHandle(page);
    await expect(handle).toHaveAttribute("aria-valuenow", String(DEFAULT_MARGIN_WIDTH));
    const header = marginCard(page, agent.id).locator("[data-ask-header]").first();
    await expect(header.locator("[data-ask-card-asked] time")).toContainText("vor 23 Std.");
    for (let width = DEFAULT_MARGIN_WIDTH; width > MIN_MARGIN_WIDTH; ) {
      width = Math.max(width - MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH);
      await handle.press("ArrowRight");
      await expect(handle).toHaveAttribute("aria-valuenow", String(width));
    }
    const what = "the margin card in German, at the narrowest column";
    const reading = await readAtHostWidth(header, CARD_HEADER);
    expect.soft(reading.failures, what).toEqual([]);
    expectNarrowCard(reading, what);
    await header.locator("[data-copy-ref] button").first().click({ trial: true });
  } finally {
    await alice.close();
  }
});
