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
import { relativeTimeLabel } from "../web/src/features/refs/relative-time";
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
  drawnField,
  expectNarrowCard,
  firstLine,
  holds,
  holdsAt,
  holdsTogether,
  hostWidth,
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
  containerWidth,
  DEFAULT_FONT,
  planner,
  resetToPlanner,
  seedAnsweredBlock,
} from "./ask-header-rows";
import { expectRootFont, LARGE_FONT, setDefaultFont, XL } from "./default-font";
import { documentEditor, indexedBlockAsk, marginCard, setSheet } from "./editor";
import { askCard, DONE, inboxPane, inboxRow, pressChangeAnswer, readingView } from "./inbox-pane";
import { COMPACT_VIEWPORT_WIDTH } from "./inbox-threads";
import { marginResizeHandle } from "./issue-page";
import { sql } from "./psql";
import { asUser } from "./users";

test.beforeEach(resetToPlanner);

const NARROW_BODY_SAMPLE_REM = 20;

function headerWidths(rem: number): number[] {
  return [
    NARROW_BODY_SAMPLE_REM * rem,
    (ASK_BODY_WIDE / DEFAULT_FONT) * rem,
    containerWidth("ask-block-line", rem),
  ].flatMap((width) => [width - 1, width]);
}

function atRem(drawn: Drawn, rem: number): Drawn {
  return {
    ...drawn,
    lines: drawn.lines?.map(
      ([from, least, most]) => [(from / DEFAULT_FONT) * rem, least, most] as const
    ),
  };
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

async function changing(host: Locator): Promise<Locator> {
  await host.getByRole("button", { name: "Change answer" }).click();
  await expect(host.getByRole("button", { name: "Save answer" })).toBeVisible();
  return host.locator("[data-ask-header]").first();
}

// SLOW(>=2s): six asks seeded, then the Inbox and Done each loaded once and three headers swept
test("the Inbox card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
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
      await holds(
        card.locator("[data-ask-header]").first(),
        CARD_HEADER,
        `the Inbox card, ${state}`
      );
    }
    await page.goto(DONE);
    const card = await pressChangeAnswer(page, answered.id);
    await expect(card.getByRole("button", { name: "Save answer" })).toBeVisible();
    await holds(
      card.locator("[data-ask-header]").first(),
      CARD_HEADER,
      "the Inbox card, answered, while the answer changes"
    );
  } finally {
    await alice.close();
  }
});

const LONG_QUESTION =
  "The mirror replays the ledger on every cold start, and the replay takes about forty minutes on the largest shard. The budget holds until the window closes, but a second replay inside the same window would overrun it. Should the mirror skip the replay when the ledger has not changed since its last snapshot, or replay it anyway and move the window?";

// SLOW(>=2s): two asks seeded, one through a personal token, the Inbox loaded once, and each
test("an open ask's header line stands above the question, and the question takes the row's whole width, from 216 px to its widest, for a long and a short header end @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long header end" });
  const token = await mintAgentToken("ask-header-sweep", "alice");
  const owned = await createAsk(issue.key, { question: LONG_QUESTION }, { ...asker, token });
  const person = await createAsk(issue.key, { question: LONG_QUESTION }, { login: "bob" });
  const { alice, page } = await alicePage(browser);
  const holdsFirstLine = (header: Locator, drawn: Drawn, what: string) =>
    holds(header, { ...drawn, kindAboveQuestion: ASK_LINE_WORDS.kind }, what);
  try {
    await page.goto("/");
    const ownedHeader = (await askCard(page, owned.id)).locator("[data-ask-header]").first();
    const asked = ownedHeader.locator("[data-ask-card-asked]");
    await expect(asked.locator("button[aria-expanded]")).toBeVisible();
    await expect(asked).toContainText(`${planner.title} (for alice)`);
    await expect(asked.locator('a[aria-label^="Open live conversation"]')).toBeVisible();
    await holdsFirstLine(
      ownedHeader,
      CARD_HEADER,
      "the Inbox card, a long question asked by a long-named agent"
    );

    const personHeader = (await askCard(page, person.id)).locator("[data-ask-header]").first();
    await expect(personHeader.locator("[data-ask-asker-name]")).toHaveText("bob");
    await holdsFirstLine(
      personHeader,
      PERSON_CARD,
      "the Inbox card, a long question asked by a person"
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six asks seeded, the Conversation loaded once, and three headers swept together
test("the compact Inbox card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    const changingHeader = await changing(page.locator(`[data-turn="ask:${answered.id}"]`));
    await holdsTogether([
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

// SLOW(>=2s): six asks seeded, the issue page loaded once, and three headers swept together
test("the margin card's header holds its layout from 216 px to its widest, whoever's turn it is and while an answer changes @phone", async ({
  browser,
}, testInfo) => {
  const { answered, issue, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser);
  try {
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await setSheet(page, testInfo.project.name, true);
    const changingHeader = await changing(marginCard(page, answered.id));
    await holdsTogether([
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

const AGES = [
  { age: "just now", interval: null, quote: "cold start" },
  { age: "45 minutes ago", interval: "45 minutes", quote: "replays the ledger" },
  { age: "23 hours ago", interval: "23 hours", quote: "the budget holds" },
  { age: "25 hours ago", interval: "25 hours", quote: "the window closes" },
  { age: "40 days ago", interval: "40 days", quote: "The owner signs" },
] as const;

// SLOW(>=2s): six asks seeded, four backdated and one answered, the issue page loaded once at
test("the margin card's header from its width at a 1280 px window up keeps kind/state/copy first and provenance in order on open asks of every age and while an answer changes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes. The owner signs the release.\n",
    title: "Margin header",
  });
  const asks = [];
  for (const { age, interval, quote } of AGES) {
    const { id } = await createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote }, question: `Who decides ${quote}?` },
      asker
    );
    if (interval !== null) {
      await sql(`update asks set created_at = now() - interval '${interval}' where id = '${id}'`);
    }
    const { ask } = await getAsk(id);
    asks.push({ age, ask });
  }
  const answered = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "The mirror" }, question: "Which mirror?" },
    asker
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "The left one." });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const now = Date.now();
    await page.clock.setFixedTime(now);
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await expectRootFont(page, DEFAULT_FONT);
    const drawn = async (header: Locator, createdAt: string, what: string): Promise<number> => {
      await expect(header.locator("[data-ask-card-asked] button[aria-expanded]")).toBeVisible();
      await expect(
        header.locator('[data-ask-card-asked] a[aria-label^="Open live conversation"]')
      ).toBeVisible();
      const time = header.locator("[data-ask-card-asked] time");
      await expect.soft(time).toHaveAttribute("datetime", createdAt);
      await expect
        .soft(time)
        .toHaveText(relativeTimeLabel(new Date(createdAt), now, "short") ?? "", {
          useInnerText: true,
        });
      const own = await hostWidth(header, CARD_HEADER);
      expect(own, `${what}: the margin card's body is under 32rem`).toBeLessThan(ASK_BODY_WIDE);
      return Math.floor(own);
    };

    const sweeps: Sweep[] = [];
    for (const { age, ask } of asks) {
      const header = marginCard(page, ask.id).locator("[data-ask-header]").first();
      await expect(header.locator("[data-ask-state-label]")).toHaveText("Open");
      const own = await drawn(header, ask.created_at, `asked ${age}`);
      sweeps.push({
        drawn: CARD_HEADER,
        from: own,
        header,
        what: `the margin card asked ${age}, from its ${own} px`,
      });
    }

    const header = await changing(marginCard(page, answered.id));
    await expect(header.locator("[data-ask-state-label]")).toHaveText("Answered");
    const what = "the margin card while its answer changes";
    const own = await drawn(header, answered.created_at, what);
    const reading = await readAtHostWidth(header, CARD_HEADER);
    expect(reading.failures, `${what}, at its ${own} px`).toEqual([]);
    expectNarrowCard(reading, what);
    await holdsTogether([
      ...sweeps,
      { drawn: CARD_HEADER, from: own, header, what: `${what}, from its ${own} px` },
    ]);
  } finally {
    await alice.close();
  }
});

const WIDENED_MARGIN = 616;

// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
test("the margin card's header, as the reader narrows its column to 280 px and widens it again, keeps its ordered groups and a one-line asker name, for a person and an agent", async ({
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

    const measured: ((typeof headers)[number] & { needs: number })[] = [];
    for (const entry of headers) {
      const { drawn, header, who } = entry;
      const reading = await readAtHostWidth(header, drawn);
      const what = `the margin card asked by ${who}, at its default ${DEFAULT_MARGIN_WIDTH} px column`;
      expect.soft(reading.failures, what).toEqual([]);
      expect(reading.width, `${what}: its body is under 32rem`).toBeLessThan(ASK_BODY_WIDE);
      expectNarrowCard(reading, what);
      const name = drawnField(reading, "asker");
      const asked = drawnField(reading, "asked").span;
      if (reading.row === null) throw new Error(`${what}: the header draws no line's end`);
      const cut = name.whole - name.drawn;
      measured.push({
        ...entry,
        needs: asked.right - asked.left + cut,
      });
    }

    const columns: { column: number; key: "ArrowLeft" | "ArrowRight" }[] = [];
    for (let column = DEFAULT_MARGIN_WIDTH; column > MIN_MARGIN_WIDTH; ) {
      column = Math.max(column - MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH);
      columns.push({ column, key: "ArrowRight" });
    }
    for (let column = MIN_MARGIN_WIDTH; column < WIDENED_MARGIN; ) {
      column += MARGIN_WIDTH_STEP;
      columns.push({ column, key: "ArrowLeft" });
    }
    for (const { column, key } of columns) {
      await handle.press(key);
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
      for (const { drawn, header, needs, who } of measured) {
        const reading = await readAtHostWidth(header, drawn);
        const body = reading.width;
        const what = `the margin card asked by ${who}, at a ${column} px column, ${body} px of body`;
        expect.soft(reading.failures, what).toEqual([]);
        if (reading.row === null) throw new Error(`${what}: the header draws no line's end`);
        if (body < ASK_BODY_WIDE) expectNarrowCard(reading, what);
        const label = drawnField(reading, "label");
        const copy = drawnField(reading, "copy");
        expect
          .soft(
            label.lines.includes(0) && copy.lines.includes(0),
            `${what}: the label and the copy control are on the first line`
          )
          .toBe(true);
        if (body >= ASK_BODY_WIDE) continue;
        const asked = drawnField(reading, "asked");
        const name = drawnField(reading, "asker");
        expect.soft(firstLine(asked), `${what}: who asked and when start the second line`).toBe(1);
        expect
          .soft(
            Math.abs(asked.span.left - reading.row.left),
            `${what}: who asked and when start at the header's left edge`
          )
          .toBeLessThanOrEqual(1);
        const room = reading.row.right - reading.row.left;
        if (needs > room) continue;
        expect
          .soft(name.drawn, `${what}: the asker's name is drawn whole`)
          .toBeGreaterThanOrEqual(name.whole - 0.5);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two asks seeded and backdated, the issue page loaded once at 1280 px, and two
test("the margin card's header while its copy control says Copied keeps its lines, and the label and the copy control on the kind's line, at the default and the narrowest column, for a person and an agent asker", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nThe mirror replays the ledger on a cold start, and the budget holds until the window closes.\n",
    title: "Copied margin",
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
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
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
    const headers = [
      {
        drawn: {
          ...CARD_HEADER,
          fields: Object.fromEntries(
            Object.entries(CARD_HEADER.fields).filter(([name]) => name !== "live link")
          ),
        },
        header: personHeader,
        who: "a person",
      },
      { drawn: CARD_HEADER, header: agentHeader, who: "an agent" },
    ] as const;

    for (const column of [DEFAULT_MARGIN_WIDTH, MIN_MARGIN_WIDTH]) {
      // A key press is a discrete event, which React commits before the event returns, so the
      // value read after each press is the one it set.
      while (Number(await handle.getAttribute("aria-valuenow")) > column) {
        await handle.press("ArrowRight");
      }
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
      for (const { drawn, header, who } of headers) {
        const what = `the margin card asked by ${who}, at a ${column} px column`;
        const before = await readAtHostWidth(header, drawn);
        expect.soft(before.failures, `${what}, before the copy`).toEqual([]);
        await header.locator("[data-copy-ref] button").click();
        const copied = header.locator('[data-copy-status="copied"]');
        await expect(copied).toBeVisible();
        const after = await readAtHostWidth(header, drawn);
        await expect(copied).toBeVisible();
        expect.soft(after.failures, `${what}, while it says Copied`).toEqual([]);
        expect
          .soft(after.lines, `${what}: the lines it draws while it says Copied`)
          .toBe(before.lines);
        const label = drawnField(after, "label");
        const copy = drawnField(after, "copy");
        expect
          .soft(
            label.lines.includes(0) && copy.lines.includes(0),
            `${what}: the label and the copy control are on the first line while it says Copied`
          )
          .toBe(true);
        await expect(copied).toHaveCount(0);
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

// SLOW(>=2s): two issues of decision blocks seeded and indexed, each issue page loaded once, and
test("a decision block's headers hold their layout from 216 px to their widest, open, answered, declined and resolved, and on a closed issue @phone", async ({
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
    await holdsTogether(openSweeps);

    await page.goto(`/issues/${closed.key}`);
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
    const resolvedBlock = documentEditor(page).locator('[data-dispatch-ask-block="yours"]');
    await expect(resolvedBlock.getByTestId("ask-resolution-badge")).toBeVisible();
    await holdsTogether([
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

// SLOW(>=2s): six asks seeded, the Conversation loaded once, and four records swept through 187
test("the answered, resolved, retracted and declined records' headers hold their layout from 216 px to their widest @phone", async ({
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
      await holds(
        turn.locator("[data-ask-header]").first(),
        recordHeader({ anchored: true, notched }),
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
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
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
    const answeredBlock = documentEditor(page).locator('[data-dispatch-ask-block="answered"]');
    await expect(answeredBlock.locator("[data-dispatch-ask-answered]")).toBeVisible();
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

// SLOW(>=2s): one ask seeded and backdated, the issue page loaded once at 1280 px in German, and
test("in German the margin card's header, as the reader narrows its column to 280 px, keeps kind/state/copy on the first line, then the one-line asker and at most its next time line, for an agent", async ({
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
    for (let column = DEFAULT_MARGIN_WIDTH; ; ) {
      const reading = await readAtHostWidth(header, CARD_HEADER);
      const what = `the margin card in German, at a ${column} px column`;
      expect.soft(reading.failures, what).toEqual([]);
      expect(reading.width, `${what}: its body is under 32rem`).toBeLessThan(ASK_BODY_WIDE);
      expectNarrowCard(reading, what);
      const label = drawnField(reading, "label");
      const copy = drawnField(reading, "copy");
      expect
        .soft(
          label.lines.includes(0) && copy.lines.includes(0),
          `${what}: the label and the copy control are on the first line`
        )
        .toBe(true);
      if (column === MIN_MARGIN_WIDTH) break;
      column = Math.max(column - MARGIN_WIDTH_STEP, MIN_MARGIN_WIDTH);
      await handle.press("ArrowRight");
      await expect(handle).toHaveAttribute("aria-valuenow", String(column));
    }
  } finally {
    await alice.close();
  }
});

const XL_SIDES = [COMPACT_VIEWPORT_WIDTH - 1, XL * LARGE_FONT] as const;

async function readsAtLargeFont(header: Locator, compact: boolean): Promise<void> {
  await expectRootFont(header.page(), LARGE_FONT);
  const copy = header.locator("[data-copy-ref] button").first();
  if (compact) await expect(copy).toHaveCSS("min-height", "44px");
  else await expect(copy).not.toHaveCSS("min-height", "44px");
}

async function cardInReadingView(page: Page, askId: string): Promise<Locator> {
  const view = readingView(page);
  // A reading view stands open only where an earlier call opened it and waited until it was
  // visible, so one count says whether this page has one to close first.
  if ((await view.count()) > 0) {
    await view.getByRole("button", { exact: true, name: "Back to the Inbox list" }).click();
    await expect(view).toHaveCount(0);
  }
  await inboxRow(page, askId).locator("time").first().click();
  await expect(view.and(page.locator(`[data-inbox-reading-row="${askId}"]`))).toBeVisible();
  return inboxPane(page).getByTestId(`ask-${askId}`);
}

// SLOW(>=2s): six asks seeded, then on each side of `xl` the Inbox, the Conversation and the
test("at a 20 px default font the cards' and records' headers hold their layout at a narrow sample and just under and at each layout switch, on both sides of xl", async ({
  browser,
}) => {
  const { answered, declined, issue, resolved, retracted, theirs, yours } = await seedAsks();
  const { alice, page } = await alicePage(browser, { hasTouch: true });
  try {
    await setDefaultFont(page, LARGE_FONT);
    const widths = headerWidths(LARGE_FONT);
    const card = atRem(CARD_HEADER, LARGE_FONT);
    for (const viewport of XL_SIDES) {
      const compact = viewport < XL * LARGE_FONT;
      const at = `at ${viewport} px with a ${LARGE_FONT} px default font`;
      await page.setViewportSize({ height: 900, width: viewport });

      await page.goto("/");
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        const host = compact ? await cardInReadingView(page, ask.id) : await askCard(page, ask.id);
        const header = host.locator("[data-ask-header]").first();
        await readsAtLargeFont(header, compact);
        await holdsAt(header, card, widths, `the Inbox card, ${state}, ${at}`);
      }

      await page.goto(`/issues/${issue.key}/conversation`);
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        const header = page.locator(`[data-turn="ask:${ask.id}"] [data-ask-header]`).first();
        await readsAtLargeFont(header, compact);
        await holdsAt(header, card, widths, `the compact card, ${state}, ${at}`);
      }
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
          atRem(recordHeader({ anchored: true, notched }), LARGE_FONT),
          widths,
          `the ${state} record, ${at}`
        );
      }
      await holdsAt(
        await changing(page.locator(`[data-turn="ask:${answered.id}"]`)),
        card,
        widths,
        `the compact card, answered, while the answer changes, ${at}`
      );

      await page.goto(`/issues/${issue.key}`);
      await page.getByRole("tab", { name: "Spec" }).click();
      if (compact) {
        const sheet = page.getByTestId("margin-sheet");
        await expect(sheet).toHaveAttribute("data-expanded", "false");
        await page.getByRole("button", { name: /^Open review panel/ }).click();
        await expect(sheet).toHaveAttribute("data-expanded", "true");
      }
      for (const [state, ask] of [
        ["waiting on you", yours],
        ["an agent's turn", theirs],
      ] as const) {
        const header = marginCard(page, ask.id).locator("[data-ask-header]").first();
        await readsAtLargeFont(header, compact);
        await holdsAt(header, card, widths, `the margin card, ${state}, ${at}`);
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one decision block seeded, answered and its issue closed, then on each side of `xl`
test("at a 20 px default font a closed issue's answered block's header holds its layout at a narrow sample and just under and at each layout switch, on both sides of xl", async ({
  browser,
}) => {
  const { issue } = await seedAnsweredBlock();
  await patchIssue(issue.key, { status: "done" });
  const { alice, page } = await alicePage(browser, { hasTouch: true });
  try {
    await setDefaultFont(page, LARGE_FONT);
    for (const viewport of XL_SIDES) {
      const compact = viewport < XL * LARGE_FONT;
      await page.setViewportSize({ height: 900, width: viewport });
      await page.goto(`/issues/${issue.key}`);
      const header = documentEditor(page).locator(
        '[data-dispatch-ask-block="decide"] header[data-ask-header]'
      );
      await expect(header.locator("[data-dispatch-ask-answered]")).toBeVisible();
      await readsAtLargeFont(header, compact);
      await holdsAt(
        header,
        atRem(ANSWERED_BLOCK, LARGE_FONT),
        headerWidths(LARGE_FONT),
        `a closed issue's answered block, at ${viewport} px with a ${LARGE_FONT} px default font`
      );
    }
  } finally {
    await alice.close();
  }
});
