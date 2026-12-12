/**
 * The ask card's second round of Threads requests: one row for each act or loss among them,
 * each read on the card Threads' record draws. A look that an audit of
 * `header-ask-card.e2e.ts` measures stays that audit's, and a colour, a weight or a place is the
 * picture round's. Each row seeds its own and reads with a mouse at 1440 and 390 px; the
 * `iphone` project reads each row tagged `@phone` at 390 px alone, with touch.
 * @stack real each row seeds its issues, questions, approval requests, answers, replies and
 * references through the server and reads the card Threads' record draws of them
 */
import { ASK_CARD_WORDS, ASK_RECORD_WORDS } from "../web/src/features/ask-body/ask-body-words";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  editArtifact,
  editComment,
  getAsk,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { drawnField, readAtHostWidth, readBylineName, type SplitWord } from "./ask-header-reader";
import { CARD_BYLINE } from "./ask-header-rows";
import { asSession } from "./inbox-threads";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

/** The agent that asks, as a Legion role's session asks. */
const asker = {
  actor: { id: "e2e-d4-card", kind: "session" as const },
  as: "agent" as const,
};

/** The question's two options, as an answer picks them. */
const OPTIONS = ["Buy the commitment now", "Hold until the offers settle"] as const;

/** The project each row writes into: every row starts from an emptied database. */
const PROJECT = "HAC";

async function project(): Promise<void> {
  await createProject({ key: PROJECT, name: "Header and card" });
}

async function newIssue(title: string, spec?: string) {
  return createIssue({
    force: true,
    project: PROJECT,
    title,
    ...(spec === undefined ? {} : { spec }),
  });
}

/** An open question on a new issue at P1, with `replies` replies written by the agent that
 *  asked and the reader in turn, the last the agent's. */
async function openQuestion(
  title: string,
  replies: number,
  options: readonly { description?: string; label: string }[] = OPTIONS.map((label) => ({
    label,
  }))
): Promise<{ askId: string; issueKey: string }> {
  const issue = await newIssue(title);
  await patchIssue(issue.key, { priority: 1 });
  const ask = await createAsk(
    issue.key,
    {
      options: [...options],
      question: "Do we buy the flat commitment now, or hold until the vendor's offers settle?",
      urgency: "high",
    },
    asker
  );
  for (let index = 0; index < replies; index += 1) {
    await createComment(
      issue.key,
      { ask_id: ask.id, body: `Reply ${index + 1}: the floor was measured again this week.` },
      (replies - 1 - index) % 2 === 0 ? asker : {}
    );
  }
  return { askId: ask.id, issueKey: issue.key };
}

/** An approval request of a new issue's spec at P2, answered `selected`, with `text` as its note
 *  or its reason. */
async function answeredApproval(
  title: string,
  selected: "Approve" | "Request changes",
  text?: string
): Promise<{ askId: string; issueKey: string }> {
  const issue = await newIssue(title, "# Rollout\n\nThe ledger moves first.\n");
  await patchIssue(issue.key, { priority: 2 });
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The rollout order." }, asker)
  );
  await answerAsk(requested.ask.id, {
    expected_edited_at: null,
    selected: [selected],
    ...(text === undefined ? {} : { text }),
  });
  return { askId: requested.ask.id, issueKey: issue.key };
}

/** The widths a row reads: 1440 and 390 px with a mouse, and on the `iphone` project 390 px
 *  alone, with touch. */
function projectWidths(): readonly (1440 | 390)[] {
  return test.info().project.name === "iphone" ? [390] : [1440, 390];
}

/** Opens the ask's own record in Threads at `width` and answers its card. */
async function threadsCard(
  page: Page,
  seed: { askId: string; issueKey: string },
  width: number
): Promise<Locator> {
  await page.setViewportSize({ height: 900, width });
  await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
  await expect(page.locator("[data-thread-record]").first()).toBeVisible();
  const card = page
    .locator(`[data-thread-record] [data-ask-card="${seed.askId}"]`)
    .filter({ visible: true })
    .first();
  await expect(card, `the record at ${width} px draws the card`).toBeVisible();
  await page.waitForLoadState("networkidle");
  return card;
}

/** The rows the card's head stands on: the distinct tops of its drawn children (row 69 of
 *  `header-ask-card.e2e.ts` reads the head the same way). */
async function headRows(card: Locator) {
  return card
    .locator("[data-ask-card-head]")
    .first()
    .evaluate((head) => {
      const items = [...head.children]
        .filter((part) => part.getBoundingClientRect().width > 0)
        .map((part) => {
          const box = part.getBoundingClientRect();
          return {
            words: part.textContent?.slice(0, 60),
            x: box.x,
            y: box.y,
            width: box.width,
            height: box.height,
          };
        });
      return { rows: new Set(items.map((part) => Math.round(part.y))).size, items };
    });
}

// "The thread head draws its order control only from two replies". A single reply has no
// order to turn over, so its head says "1 reply" and nothing more; from two the control stands.
// SLOW(>=2s): two questions seeded with their replies, then each record loaded at two widths.
test("d4 CR-25: the thread head draws its order control only from two replies @phone", async ({
  page,
}) => {
  await project();
  const one = await openQuestion("Hold the ledger's cost under its cap", 1);
  const two = await openQuestion("Hold the mirror's cost under its cap", 2);
  for (const width of projectWidths()) {
    const single = await threadsCard(page, one, width);
    await expect(
      single.locator("[data-thread-head]").first(),
      `a thread of one reply at ${width} px: its head counts it`
    ).toContainText("1 reply");
    await expect(
      single.locator("[data-reply]"),
      `a thread of one reply at ${width} px: the reply is drawn`
    ).toHaveCount(1);
    await expect(
      single.locator("[data-thread-order]"),
      `a thread of one reply at ${width} px: no order control`
    ).toHaveCount(0);
    const pair = await threadsCard(page, two, width);
    await expect(
      pair.locator("[data-thread-head]").first(),
      `a thread of two replies at ${width} px: its head counts them`
    ).toContainText("2 replies");
    await expect(
      pair.locator("[data-thread-order]").first(),
      `a thread of two replies at ${width} px: the order control`
    ).toBeVisible();
  }
});

// "An answered approval request's head names its state as the design's 9.6 does ('Approved vN'
// or 'Changes requested'), the same word as its row. It does not say 'Answered'." The head of an
// approval request also stays one row at 390 px, with its longest state word.
// SLOW(>=2s): two approval requests seeded and answered, then each record loaded at two widths.
test("d4 CR-26: an answered approval request's head says Approved vN or Changes requested, on one row @phone", async ({
  page,
}) => {
  await project();
  const approved = await answeredApproval("The ledger's rollout plan", "Approve");
  const changes = await answeredApproval(
    "The archive's rollout plan",
    "Request changes",
    "The archive's step needs its own section."
  );
  for (const width of projectWidths()) {
    for (const [seed, word, named] of [
      [approved, "Approved v1", "the approved request"],
      [changes, ASK_CARD_WORDS.changes_requested, "the request whose changes were asked"],
    ] as const) {
      const card = await threadsCard(page, seed, width);
      const state = card.locator("[data-ask-card-head] [data-ask-state]");
      await expect(state.first(), `${named} at ${width} px: its head's state`).toHaveText(word);
      await expect(state, `${named} at ${width} px: one state word`).toHaveCount(1);
      await expect(
        card.locator("[data-ask-card-head]").first(),
        `${named} at ${width} px: its head never says Answered`
      ).not.toContainText(ASK_CARD_WORDS.answered);
      if (width === 390) {
        const head = await settledValue(`${named} at 390 px: the card's head`, () =>
          headRows(card)
        );
        expect
          .soft(
            head.rows,
            `${named} at 390 px: the card's head stands on one row: ${JSON.stringify(head.items)}`
          )
          .toBe(1);
      } else {
        const kind = card.locator('[data-ask-kind="approval"]');
        const label = kind.locator("[data-ask-kind-word]");
        await expect(label).not.toHaveClass(/sr-only/);
        const boundary = await card.evaluate((element) => {
          const head = element.querySelector("[data-ask-card-head]");
          const labels = head?.firstElementChild;
          const controls = head?.querySelector("[data-ask-head-controls]");
          if (
            head === null ||
            head === undefined ||
            labels === null ||
            labels === undefined ||
            controls === null ||
            controls === undefined
          ) {
            throw new Error("The approval head is missing a measured group");
          }
          const style = getComputedStyle(head);
          return Math.ceil(
            labels.getBoundingClientRect().width +
              controls.getBoundingClientRect().width +
              Number.parseFloat(style.columnGap) +
              Number.parseFloat(style.paddingLeft) +
              Number.parseFloat(style.paddingRight) +
              2
          );
        });
        for (const [cardWidth, collapsed] of [
          [boundary - 2, true],
          [boundary + 2, false],
        ] as const) {
          await card.evaluate((element, size) => {
            element.style.width = `${size}px`;
          }, cardWidth);
          await expect
            .poll(() => label.evaluate((element) => element.classList.contains("sr-only")), {
              message: `${named}: kind becomes its existing mark below its measured fit and returns above it, at ${cardWidth} px`,
            })
            .toBe(collapsed);
          expect(
            (await kind.ariaSnapshot()).match(/Approval request/g),
            "one full accessible kind name"
          ).toHaveLength(1);
          await expect
            .poll(() => headRows(card).then((head) => head.rows), {
              message: `${named}: one head row at ${cardWidth} px, beside its fit boundary`,
            })
            .toBe(1);
        }
        await card.evaluate((element) => {
          element.style.removeProperty("width");
        });
      }
    }
  }
});

// SLOW(>=2s): two historical requests and their later opposite reviews, then their cards.
test("d4 CR-26 history: a later document review cannot relabel a settled request @phone", async ({
  page,
}) => {
  await project();
  const approved = await answeredApproval("The ledger's historical review", "Approve");
  const changes = await answeredApproval(
    "The mirror's historical review",
    "Request changes",
    "Keep the rollback documented."
  );
  for (const [seed, later, originalWord] of [
    [approved, "Request changes", "Approved v1"],
    [changes, "Approve", "Changes requested"],
  ] as const) {
    const original = (await getAsk(seed.askId)).ask;
    expect(original.approval, "the settled request records the reviewed document").toBeDefined();
    if (original.approval === undefined) throw new Error("No document on the approval request");
    expect(original.approval.version, "the historical request reviewed version 1").toBe(1);
    await editArtifact(
      original.approval.artifact_id,
      {
        ops: [{ after: "end", markdown: "The mirror follows a day later.", op: "insert" }],
        summary: "The next rollout",
      },
      asker
    );
    const requested = withOpenedAsk(
      await requestApproval(
        original.approval.artifact_id,
        { summary: "Review the next rollout." },
        asker
      )
    );
    expect(requested.ask.id, "the later review belongs to a different request").not.toBe(
      seed.askId
    );
    await answerAsk(requested.ask.id, {
      expected_edited_at: requested.ask.edited_at,
      selected: [later],
      text: later === "Request changes" ? "Keep the rollback documented." : undefined,
    });
    for (const width of projectWidths()) {
      const card = await threadsCard(page, seed, width);
      await expect(
        card.locator("[data-ask-card-head] [data-ask-state]"),
        `the historical request at ${width} px keeps its own result after ${later} on version 2`
      ).toHaveText(originalWord);
      const selected = card.getByRole("img", { name: "Selected" });
      await expect(selected, "the historical choice is still selected").toHaveCount(1);
      await expect(
        selected,
        "only this request's positive approval result gets a green tick"
      ).toHaveClass(originalWord === "Approved v1" ? /text-page-passed/ : /text-page-ink/);
    }
    expect((await getAsk(seed.askId)).ask.approval?.version).toBe(1);
  }
});

// The part taken: "an unlabelled free-text note gets its label ('Other')". A question's
// answer text beside a picked option is drawn under "Other"; an approval request's note is not,
// since "Other" is never on an approval (the design's Part 2, 9.2 row 10a).
// SLOW(>=2s): a question and an approval request seeded and answered, then each record loaded.
test("d4 CR-20: a question's free text beside its pick stands under Other, an approval's note under none @phone", async ({
  page,
}) => {
  await project();
  const question = await openQuestion("Hold the archive's cost under its cap", 0);
  const note = "Buy it before the offers move again next week.";
  await answerAsk(question.askId, {
    expected_edited_at: null,
    selected: [OPTIONS[0]],
    text: note,
  });
  const reason = "The archive's step needs its own section.";
  const approval = await answeredApproval("The archive's rollout plan", "Request changes", reason);
  for (const width of projectWidths()) {
    const card = await threadsCard(page, question, width);
    const record = card.getByTestId(`ask-${question.askId}`);
    const other = record.getByText(ASK_RECORD_WORDS.other, { exact: true });
    await expect(other, `the question at ${width} px: "Other" over its free text`).toHaveCount(1);
    const words = record.getByText(note, { exact: true });
    await expect(words, `the question at ${width} px: its free text`).toBeVisible();
    const otherBox = await other.boundingBox();
    const wordsBox = await words.boundingBox();
    expect(
      (wordsBox?.y ?? 0) - (otherBox?.y ?? 0),
      `the question at ${width} px: the free text stands under "Other"`
    ).toBeGreaterThan(0);
    const request = await threadsCard(page, approval, width);
    const requestRecord = request.getByTestId(`ask-${approval.askId}`);
    await expect(
      requestRecord.getByText(reason, { exact: true }),
      `the approval request at ${width} px: its reason`
    ).toBeVisible();
    await expect(
      requestRecord.getByText(ASK_RECORD_WORDS.other, { exact: true }),
      `the approval request at ${width} px: no "Other"`
    ).toHaveCount(0);
  }
});

// "'Referenced by (N)' stands in one place, as one quiet control under the controls ...
// with its chevron". A settled ask drew it over its replies; it stands under the reply box's
// own line, as an open ask's stands under its answer's.
// And "one divider between the question and its thread on every ask, open or settled".
// SLOW(>=2s): two questions seeded, one answered and referenced, then each record loaded.
test("d4 CR-24 and CR-28: Referenced by stands under a settled ask's controls, and every thread stands under one rule @phone", async ({
  page,
}) => {
  await project();
  const settled = await openQuestion("The vendor's renewal, before the cap moves", 1);
  await answerAsk(settled.askId, { expected_edited_at: null, selected: [OPTIONS[0]] });
  const notes = await newIssue("The cap's notes, which cite the question");
  await createComment(
    notes.key,
    {
      body: `The cap is asked in [the question](dispatch://${settled.issueKey}/ask/${settled.askId}).`,
    },
    asker
  );
  await expect
    .poll(async () => (await getAsk(settled.askId)).ask.referenced_by_count ?? 0, {
      message: `${settled.askId} is referenced`,
      timeout: 20_000,
    })
    .toBeGreaterThan(0);
  const open = await openQuestion("The mirror's renewal, before the cap moves", 1);
  for (const width of projectWidths()) {
    const card = await threadsCard(page, settled, width);
    const references = card.getByRole("button", { name: /^Referenced by \(1\)$/ });
    await expect(references, `the settled ask at ${width} px: Referenced by`).toHaveCount(1);
    await expect(
      references.locator("svg"),
      `the settled ask at ${width} px: Referenced by draws its chevron`
    ).toHaveCount(1);
    // The reply box's own send, which submits the box's form: Threads also draws a plain Reply
    // under each reply's words, so the send is told from those by its submit type.
    const reply = card
      .getByRole("button", { exact: true, name: "Reply" })
      .and(card.locator('[type="submit"]'));
    await expect(reply, `the settled ask at ${width} px: its reply box's Reply`).toBeVisible();
    const lastReply = card.locator("[data-reply]").last();
    const referencesBox = await references.boundingBox();
    const replyBox = await reply.boundingBox();
    const lastReplyBox = await lastReply.boundingBox();
    expect(
      (referencesBox?.y ?? 0) - ((replyBox?.y ?? 0) + (replyBox?.height ?? 0)),
      `the settled ask at ${width} px: Referenced by stands under the reply box's Reply`
    ).toBeGreaterThanOrEqual(0);
    expect(
      (referencesBox?.y ?? 0) - ((lastReplyBox?.y ?? 0) + (lastReplyBox?.height ?? 0)),
      `the settled ask at ${width} px: Referenced by stands under the replies`
    ).toBeGreaterThanOrEqual(0);
    for (const [seed, named] of [
      [settled, "the settled ask"],
      [open, "the open ask"],
    ] as const) {
      const scope = await threadsCard(page, seed, width);
      const thread = scope.getByTestId(`thread-${seed.askId}`);
      await expect(thread, `${named} at ${width} px: its thread`).toBeVisible();
      expect(
        await thread.evaluate((section) => getComputedStyle(section).borderTopWidth),
        `${named} at ${width} px: one rule over its thread`
      ).toBe("1px");
    }
  }
});

// Two acts: "a settled card draws no priority chevron" (the chevron says the control
// opens a list, from 768 px up), and "an option's description draws an internal address as
// its reference".
// SLOW(>=2s): two questions seeded, one answered, then each record loaded.
test("d4 CR-21: a settled card's priority draws no chevron, and an option's address draws as its reference @phone", async ({
  page,
}) => {
  await project();
  const cited = await newIssue("The ledger's cap, which the option cites");
  const open = await openQuestion("The ledger's renewal, before the cap moves", 0, [
    { description: `Read dispatch://${cited.key} before you pick it.`, label: OPTIONS[0] },
    { label: OPTIONS[1] },
  ]);
  const settled = await openQuestion("The mirror's renewal, before the cap moves", 0);
  await answerAsk(settled.askId, { expected_edited_at: null, selected: [OPTIONS[0]] });
  for (const width of projectWidths()) {
    const openCard = await threadsCard(page, open, width);
    const option = openCard.locator("[data-ask-options] label").first();
    await expect(option, `the open ask at ${width} px: its first option`).toBeVisible();
    await expect(
      option.locator(`a[href*="/issues/${cited.key}"]`),
      `the open ask at ${width} px: the option's address is a reference to ${cited.key}`
    ).toHaveCount(1);
    await expect(
      option,
      `the open ask at ${width} px: the option draws no raw address`
    ).not.toContainText("dispatch://");
    if (width === 1440) {
      await expect(
        openCard.locator("[data-ask-priority] svg"),
        "the open ask at 1440 px: its priority draws its mark and its chevron"
      ).toHaveCount(2);
      const settledCard = await threadsCard(page, settled, width);
      await expect(
        settledCard.locator("[data-ask-priority]").first(),
        "the settled ask at 1440 px: its priority"
      ).toBeVisible();
      await expect(
        settledCard.locator("[data-ask-priority] svg"),
        "the settled ask at 1440 px: its priority draws its mark and no chevron"
      ).toHaveCount(1);
    }
  }
});

/** P0's mark as the page draws it: on the card of `askId`, and on the page's own header - each
 *  the first picture of a drawn priority trigger, the square of one rounded square or the three
 *  bars (`PriorityControl.tsx`). */
async function priorityMarks(page: Page, askId: string) {
  return page.evaluate((id) => {
    const markOf = (trigger: Element | undefined) => {
      const picture = trigger?.querySelector("svg");
      if (picture === null || picture === undefined) return "none";
      return picture.querySelectorAll("rect").length === 3 ? "bars" : "square";
    };
    const triggers = [...document.querySelectorAll("[data-issue-priority]")].filter(
      (trigger) => trigger.getBoundingClientRect().width > 0
    );
    return {
      card: markOf(triggers.find((trigger) => trigger.closest(`[data-ask-card="${id}"]`) !== null)),
      header: markOf(triggers.find((trigger) => trigger.closest("[data-ask-card]") === null)),
    };
  }, askId);
}

// "Use the same priority mark as the header". The page that owns a card names
// P0's mark: today's Dashboard stands inside the new page's words too (`NoTooltips`), and its
// header draws the square, so the words a card stands in never decide it.
// SLOW(>=2s): one question at P0, then four pages that draw its card.
test("d4 CR-21: a card's P0 mark is the one its page's header draws", async ({ page }) => {
  await project();
  const seed = await openQuestion("The ledger's cap, at the top of the queue", 0);
  await patchIssue(seed.issueKey, { priority: 0 });
  await page.setViewportSize({ height: 900, width: 1440 });
  for (const [address, mark, where] of [
    [`/issues/${seed.issueKey}/dashboard`, "square", "today's Dashboard"],
    [`/issues/${seed.issueKey}/conversation`, "square", "today's Conversation"],
    [`/issues/${seed.issueKey}/dashboard?issue_page=new`, "bars", "the new page's Dashboard"],
    [`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`, "bars", "Threads"],
  ] as const) {
    await page.goto(address);
    await expect(
      page.locator(`[data-ask-card="${seed.askId}"] [data-ask-priority]`).filter({ visible: true }),
      `${where}: the card draws the issue's priority`
    ).toHaveCount(1);
    await expect
      .poll(() => priorityMarks(page, seed.askId), {
        message: `${where}: P0's mark on the card and on the page's header`,
      })
      .toEqual({ card: mark, header: mark });
  }
});

/** Each line of the citation of `address` on `card` that starts or ends with "·", read as the
 *  card narrows from the width its page gives it to 280 px, 2 px at a time, and at how many of
 *  those widths the citation took more than one line. A line is the citation's drawn characters
 *  whose middles stand within 6 px of each other, as the audit of a byline's "·" reads them
 *  (`header-ask-card.e2e.ts`). */
async function citationLineEnds(card: Locator, address: string) {
  return card.evaluate((element, href) => {
    const link = element.querySelector(`a[data-dispatch-ref="${href}"]`);
    if (link === null) throw new Error(`the card draws no link to ${href}`);
    const range = document.createRange();
    const faults: string[] = [];
    let wrapped = 0;
    const natural = Math.floor(element.getBoundingClientRect().width);
    try {
      for (let width = natural; width >= 280; width -= 2) {
        element.style.width = `${width}px`;
        const boxes: { members: { character: string; left: number }[]; middle: number }[] = [];
        const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const text = node.textContent ?? "";
          for (let index = 0; index < text.length; index += 1) {
            const character = text.charAt(index);
            if (character.trim() === "") continue;
            range.setStart(node, index);
            range.setEnd(node, index + 1);
            const rect = [...range.getClientRects()].find(
              (each) => each.width > 0 && each.height > 0
            );
            if (rect === undefined) continue;
            const middle = rect.top + rect.height / 2;
            const drawn = { character, left: rect.left };
            const box = boxes.find((candidate) => Math.abs(candidate.middle - middle) < 6);
            if (box === undefined) boxes.push({ members: [drawn], middle });
            else box.members.push(drawn);
          }
        }
        if (boxes.length > 1) wrapped += 1;
        boxes.sort((one, other) => one.middle - other.middle);
        for (const [index, { members }] of boxes.entries()) {
          members.sort((one, other) => one.left - other.left);
          const words = members.map((each) => each.character).join("");
          if (members.at(0)?.character === "·") {
            faults.push(`${width} px: line ${index + 1} starts with "·": ${words}`);
          }
          if (members.at(-1)?.character === "·") {
            faults.push(`${width} px: line ${index + 1} ends with "·": ${words}`);
          }
        }
      }
    } finally {
      element.style.removeProperty("width");
    }
    return { faults, wrapped };
  }, address);
}

// CR-21's "a reference never breaks at its ' · '", through a run of them. A Legion session titles
// itself `Legion <role> · <ISSUE>` (`packages/pi-legion/src/session-title.ts`), and a citation
// names an edited post `<KEY> · comment by <author> · edited` (`refs/post-citation.ts`), so a
// comment a Legion reviewer wrote and then edited is cited with the run "reviewer · HAC-1 ·
// edited". The run stays on one line, so no line of the citation starts or ends with "·" at any
// width its card is narrowed to.
// SLOW(>=2s): a question, a session's comment, its edit and a reply seeded, then the record
// loaded at two widths and its card laid out at each width down to 280 px.
test("d4 CR-21: a citation keeps its run of separators on one line, so no line of it starts or ends with one @phone", async ({
  page,
}) => {
  await project();
  const seed = await openQuestion("The floor's measure, corrected by its reviewer", 0);
  const reviewer = {
    last_seen: Date.now(),
    session_id: "d4-citation",
    title: `Legion reviewer · ${seed.issueKey}`,
  };
  await setLiveSessions([reviewer]);
  const by = asSession(reviewer);
  const cited = await createComment(seed.issueKey, { body: "Measured on Monday." }, by);
  await editComment(cited.id, { body: "Measured again on Tuesday." }, by);
  const address = `dispatch://${seed.issueKey}/comment/${cited.id}`;
  await createComment(
    seed.issueKey,
    { ask_id: seed.askId, body: `${address} holds the new measure; read it first.` },
    asker
  );
  const citation = `${seed.issueKey} · comment by ${reviewer.title} · edited`;
  for (const width of projectWidths()) {
    const card = await threadsCard(page, seed, width);
    const link = card.locator(`[data-reply] a[data-dispatch-ref="${address}"]`);
    await expect(link, `the reply at ${width} px: its citation`).toHaveText(citation);
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const read = await citationLineEnds(card, address);
    expect(
      read.wrapped,
      `the citation at ${width} px takes two lines at some width of its card`
    ).toBeGreaterThan(0);
    expect(
      read.faults,
      `the citation at ${width} px: a line of it starts or ends with a separator`
    ).toEqual([]);
  }
});

/** The issue key's run both bylines' titles end in, which the name draws apart from the role's
 *  words. */
const BYLINE_KEY_RUN = "· HAC-1196";

/** Two Legion roles' titles, each ending in the issue key, read in a byline at 390 px. The first
 *  word of the first, `splits`, is wider than the asker's line there, so it can stand only split
 *  across lines; every word of the second fits the line, so none of them is split. */
const BYLINE_TITLES = [
  {
    named: "the byline whose first word is wider than the line",
    splits: "Overnight-dashboard-build-and-verification-runner",
    title: "Overnight-dashboard-build-and-verification-runner reads the ledger · HAC-1196",
  },
  {
    named: "the byline whose every word fits the line",
    splits: null,
    title: "Legion reviewer of the ledger's quarterly cap and its mirror replay · HAC-1196",
  },
] as const;

/** Each break inside a word of `split` that the byline refuses: any break inside the issue key,
 *  which reads as another issue, and a break inside any other word anywhere but directly after
 *  one of its own hyphens, which falls between two letters. */
function wordBreakFaults(split: readonly SplitWord[]): string[] {
  const faults: string[] = [];
  for (const { key, parts, word } of split) {
    if (key) {
      faults.push(`the issue key "${word}" breaks inside itself: ${parts.join(" | ")}`);
      continue;
    }
    for (const part of parts.slice(0, -1)) {
      if (!part.endsWith("-")) faults.push(`"${word}" breaks after "${part}", not after a hyphen`);
    }
  }
  return faults;
}

// "No age, name, word or issue key breaks inside itself on a phone": the byline draws an
// agent's name whole, with no ellipsis, no clamp and no run cut on one line, none of it clipped
// by its box and none of it past the byline's right edge. Where the name takes more than one
// line it wraps between whole words, and the issue key its title ends in stands whole on one
// line. A word wider than the line, which no break between words can fit, breaks only directly
// after one of its own hyphens, never between two letters, and the row records where it breaks
// on each project. The name is read as rows 25 and 63 of `header-ask-card.e2e.ts` read it
// (`readBylineName`).
// SLOW(>=2s): two sessions and two questions seeded, then each record loaded at 390 px.
test("d4 CR-17: a byline draws an agent's name whole, a word wider than the line breaking only after its own hyphen @phone", async ({
  page,
}) => {
  await project();
  const sessions = BYLINE_TITLES.map(({ title }, index) => ({
    last_seen: Date.now(),
    session_id: `d4-byline-${index}`,
    title,
  }));
  await setLiveSessions(sessions);
  const issue = await newIssue("The ledger's renewal, asked by two roles");
  for (const [index, { named, splits, title }] of BYLINE_TITLES.entries()) {
    const session = sessions[index];
    if (session === undefined) throw new Error(`${named}: no session seeded`);
    const ask = await createAsk(
      issue.key,
      {
        options: OPTIONS.map((label) => ({ label })),
        question: "Do we buy the flat commitment now, or hold until the vendor's offers settle?",
        urgency: "high",
      },
      asSession(session)
    );
    const card = await threadsCard(page, { askId: ask.id, issueKey: issue.key }, 390);
    const says = (read: string) => `${named}: ${read}`;
    const byline = card.locator("[data-ask-byline]").first();
    const name = byline.locator("[data-agent-name]").first();
    await expect(name, says("the whole name is the byline's own text")).toContainText(title);
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const read = await readBylineName(byline);
    const splitWords = read.split.map(({ word }) => word);
    if (splits === null) {
      expect.soft(splitWords, says("no line breaks inside a word")).toEqual([]);
    } else {
      // Recorded before the assertions below, so a run records the break whatever they find.
      const broken = read.split.find(({ word }) => word === splits);
      const where =
        broken === undefined
          ? `${JSON.stringify(splits)} stands on one line`
          : broken.parts.map((part) => JSON.stringify(part)).join(" | ");
      const info = test.info();
      info.annotations.push({
        description: `${info.project.name}: ${where}`,
        type: "cr17-break",
      });
      console.log(`cr17-break ${info.project.name}: ${where}`);
      expect
        .soft(splitWords, says("its first word, wider than the line, is split"))
        .toContain(splits);
    }

    // The whole name is drawn: no ellipsis or clamp, no run cut on one line, none of it clipped.
    expect
      .soft(read.cut, says("nothing in the asker's box draws an ellipsis or clamps it"))
      .toEqual([]);
    const cutRun = byline.locator("[data-ask-asker-name] [data-name-cut]");
    await expect.soft(cutRun, says("the name draws no run cut on one line")).toHaveCount(0);
    const reading = await readAtHostWidth(byline, CARD_BYLINE);
    const asker = drawnField(reading, "asker");
    expect
      .soft(asker.drawn, says("the name's whole text is drawn, none of it clipped by its box"))
      .toBeGreaterThanOrEqual(asker.whole - 0.5);
    expect
      .soft(asker.span.right, says("nothing of the name passes the byline's right edge"))
      .toBeLessThanOrEqual(reading.head.right + 1);
    expect
      .soft(read.key, says("the issue key stands whole on one line"))
      .toEqual({ lines: 1, text: BYLINE_KEY_RUN });
    const faults = wordBreakFaults(read.split);
    expect
      .soft(faults, says("each break inside a word falls directly after one of its own hyphens"))
      .toEqual([]);
  }
});
