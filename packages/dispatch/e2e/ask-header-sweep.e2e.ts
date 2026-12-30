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
import { ASK_LINE_WORDS } from "../web/src/features/ask-body/ask-body-words";
import {
  DEFAULT_MARGIN_WIDTH,
  MARGIN_WIDTH_STEP,
  MIN_MARGIN_WIDTH,
} from "../web/src/features/margin/margin-width";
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
  ANSWERED_BLOCK,
  ASK_BODY_WIDE,
  asker,
  CARD_HEADER,
  DEFAULT_FONT,
  planner,
  resetToPlanner,
} from "./ask-header-rows";
import { expectRootFont } from "./default-font";
import { documentEditor, indexedBlockAsk, marginCard, setSheet } from "./editor";
import { askCard, DONE, pressChangeAnswer } from "./inbox-pane";
import { marginResizeHandle } from "./issue-page";
import { sql } from "./psql";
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

async function alicePage(browser: Browser, options: BrowserContextOptions = {}) {
  const alice = await asUser(browser, "alice", options);
  const page = await alice.newPage();
  await page.clock.setFixedTime(Date.now() + 59 * 60_000);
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

test("the Inbox card's narrow header holds its layout, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto("/");
    for (const [state, ask] of [
      ["waiting on you", yours],
      ["an agent's turn", theirs],
    ] as const) {
      const card = await askCard(page, ask.id);
      await holdsAt(
        card.locator("[data-ask-header]").first(),
        CARD_HEADER,
        NARROW_WIDTHS,
        `the Inbox card, ${state}`
      );
    }
    await page.goto(DONE);
    const card = await pressChangeAnswer(page, answered.id);
    await expect(card.getByRole("button", { name: "Save answer" })).toBeVisible();
    await holdsAt(
      card.locator("[data-ask-header]").first(),
      CARD_HEADER,
      NARROW_WIDTHS,
      "the Inbox card, answered, while the answer changes"
    );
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
    const ownedHeader = (await askCard(page, owned.id)).locator("[data-ask-header]").first();
    const asked = ownedHeader.locator("[data-ask-card-asked]");
    await expect(asked.locator("button[aria-expanded]")).toBeVisible();
    await expect(asked).toContainText(`${planner.title} (for alice)`);
    /** What the card shows, not what its markup holds: the card draws the name as a flex line,
        which drops a text node that holds only a space, so the space before the person the agent
        writes for has to stand inside that part. */
    const shown = await asked.evaluate((element) => {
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
    await expect(asked.locator('a[aria-label^="Open live conversation"]')).toBeVisible();
    await holdsAt(
      ownedHeader,
      { ...CARD_HEADER, kindAboveQuestion: ASK_LINE_WORDS.kind },
      NARROW_WIDTHS,
      "the Inbox card, a long question asked by a long-named agent"
    );

    const personHeader = (await askCard(page, person.id)).locator("[data-ask-header]").first();
    await expect(personHeader.locator("[data-ask-asker-name]")).toHaveText("bob");
    await holdsAt(
      personHeader,
      { ...PERSON_CARD, kindAboveQuestion: ASK_LINE_WORDS.kind },
      NARROW_WIDTHS,
      "the Inbox card, a long question asked by a person"
    );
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
    await page.getByRole("tab", { name: "Spec" }).click();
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
  await sql(`update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`);
  const person = await createAsk(issue.key, {
    anchor: { artifact: "spec", quote: "the budget holds" },
    question: "Which budget?",
  });
  await sql(`update asks set created_at = now() - interval '45 minutes' where id = '${person.id}'`);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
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
        drawn: ANSWERED_BLOCK,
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

async function holdsFailedCopy(header: Locator, drawn: Drawn, what: string): Promise<void> {
  const widths = [NARROWEST, WIDEST] as const;
  const before = await holdsAt(header, drawn, widths, `${what}, before its copy`);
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

// SLOW(>=2s): six asks and two issues of decision blocks seeded, the Inbox, three issue pages and
// If this test fails because it is brittle, delete it.
test("a failed copy's words stand on a line of their own under the header's first line, inside the header, with the reference selectable, in the Inbox card, the margin card, a decision block and the records @phone", async ({
  browser,
}, testInfo) => {
  const { answered, closed, issue, open, resolved, yours } = await seedCopyPlaces();
  const { alice, page } = await alicePage(browser);
  try {
    await failCopies(page);
    await page.goto("/");
    const card = await askCard(page, yours.id);
    await holdsFailedCopy(card.locator("[data-ask-header]").first(), CARD_HEADER, "the Inbox card");

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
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
      ANSWERED_BLOCK,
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
  const before = await read("before its copy");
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

// SLOW(>=2s): six asks, a person's ask and two issues of decision blocks seeded, the Inbox,
// If this test fails because it is brittle, delete it.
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
    for (const [who, ask, drawn] of [
      ["an agent", yours, CARD_HEADER],
      ["a person", person, PERSON_CARD],
    ] as const) {
      const card = await askCard(page, ask.id);
      await holdsCopied(
        card.locator("[data-ask-header]").first(),
        drawn,
        `the Inbox card asked by ${who}`
      );
    }

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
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
      ANSWERED_BLOCK,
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
  await sql(`update asks set created_at = now() - interval '23 hours' where id = '${agent.id}'`);
  const alice = await asUser(browser, "alice", { locale: "de-DE" });
  try {
    const page = await alice.newPage();
    await page.clock.setFixedTime(Date.now());
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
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
