import { expect, type Locator, type Page } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  getAsk,
  handAskOn,
  listMyReplies,
  patchIssue,
} from "./api";
import { dashboardAskRow } from "./ask-card-head-surfaces";
import { drawer, openDrawerRow, peekTrigger } from "./inbox-drawer";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import {
  agentRowId,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { nodeRow, nodeRows } from "./issue-page-g";
import { sessionIds } from "./session-ids";
import { settledState } from "./settled";

const writer = {
  actor: { id: "head-detail-writer", kind: "session" as const },
  as: "agent" as const,
};
const options = [{ label: "Buy the commitment now" }, { label: "Hold until offers settle" }];
const decisionIssueTitle = "Ledger decisions";
const openQuestion = "Do we buy the commitment now, or wait for the offers to settle?";
const answeredQuestion = "Which floor does the mirror move to first?";
const longQuestion = Array.from(
  { length: 40 },
  (_, n) =>
    `Paragraph ${n + 1}. The ledger's monthly cap was measured again this week, and the floor moved twice since the first offer. Say whether the cap holds through the quarter and what the mirror does with the rows the move leaves behind.`
).join("\n\n");
const replies = [
  "Reply 1: the floor was measured again this week.",
  "Reply 2: the offer still holds for the quarter.",
  "Reply 3: the mirror is ready for the move.",
] as const;

async function projectIssue(title: string) {
  await createProject({ key: "DETAIL", name: "Card head detail" });
  const issue = await createIssue({ project: "DETAIL", title });
  await patchIssue(issue.key, { priority: 1, status: "backlog" });
  return issue;
}

async function openInbox(page: Page, rowId: string): Promise<Locator> {
  await page.goto("/?assignee=everyone");
  await expect(
    page.locator(`[data-inbox-row="${rowId}"]`).filter({ visible: true }).first()
  ).toBeVisible();
  await selectRow(page, rowId);
  await expect(inboxPane(page)).toBeVisible();
  return (page.viewportSize()?.width ?? 0) < 768 ? readingView(page) : inboxPane(page);
}

function card(scope: Page | Locator, id: string): Locator {
  return scope.locator(`[data-ask-card="${id}"]`).filter({ visible: true }).first();
}

type DetailArgs<Seed extends () => Promise<unknown>> = {
  page: Page;
  scene: Awaited<ReturnType<Seed>>;
};

export function cardHeadDetailChecks() {
  async function seedThreads() {
    await setLiveSessions([THREAD_SESSION]);
    const issue = await projectIssue("The mirror's nightly window");
    const firstReply = "The mirror's window moved an hour later last night.";
    const firstAgent = "Take the mirror's window back to its old hour tonight.";
    const reply = await seedCommentThread(issue.key, firstReply, "The window moves back tonight.");
    const agent = await seedAgentThread({ body: firstAgent, replies: ["The window is back."] });
    return {
      threads: [
        { first: firstReply, glyph: "❝", kind: "Comment", row: replyRowId(reply) },
        { first: firstAgent, glyph: "✦", kind: "Agent message", row: agentRowId(agent) },
      ],
    };
  }
  const threads = {
    seed: seedThreads,
    async read({ page, scene }: DetailArgs<typeof seedThreads>) {
      await holdReadMarks(page);
      for (const width of [1440, 390]) {
        await page.setViewportSize({ width, height: 900 });
        for (const thread of scene.threads) {
          const pane = await openInbox(page, thread.row);
          const head = pane.locator("[data-ask-card-head]").first();
          await expect(head, `${thread.kind} head at ${width}`).toBeVisible();
          const kind = head.locator("[data-inbox-kind], [data-ask-kind]").filter({ visible: true });
          await expect(kind, `${thread.kind} kind at ${width}`).toHaveCount(1);
          await expect(kind).toContainText(thread.kind);
          await expect(kind).toContainText(thread.glyph);
          await expect(head).not.toContainText(thread.first);
          await expect(pane.getByText(thread.first, { exact: true })).toHaveCount(1);
        }
      }
    },
  };

  async function seedDecisions() {
    const issue = await projectIssue(decisionIssueTitle);
    const open = await createAsk(
      issue.key,
      { options, question: openQuestion, urgency: "high" },
      writer
    );
    for (const [i, body] of replies.entries()) {
      await createComment(issue.key, { ask_id: open.id, body }, i === 1 ? {} : writer);
    }
    const answered = await createAsk(
      issue.key,
      { options, question: answeredQuestion, urgency: "med" },
      writer
    );
    await answerAsk(answered.id, {
      expected_edited_at: null,
      selected: ["Buy the commitment now"],
      text: "The first floor holds.",
    });
    // A session reply returns the answered question to the reader's Inbox as a Reply row.
    await createComment(
      issue.key,
      { ask_id: answered.id, body: "The settled floor is ready." },
      writer
    );
    const long = await createAsk(issue.key, { question: longQuestion, urgency: "low" }, writer);
    return { issue: issue.key, open: open.id, answered: answered.id, long: long.id };
  }

  /** Reads actual text boxes, including clipping by ancestors, rather than just DOM text. */
  async function textCut(scope: Locator): Promise<string[]> {
    return scope.evaluate((root) => {
      const faults: string[] = [];
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const parent = node.parentElement;
        if (parent === null || !(node.textContent ?? "").trim() || !parent.checkVisibility())
          continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const rects = [...range.getClientRects()].filter(
          (rect) => rect.width > 0 && rect.height > 1
        );
        const cardRoot = root.closest("[data-ask-card]") ?? root;
        // Screen-reader-only text has a one-pixel clipping box. It is not drawn text.
        let screenReaderOnly = false;
        for (
          let box: HTMLElement | null = parent;
          box !== null && cardRoot.contains(box);
          box = box.parentElement
        ) {
          const bounds = box.getBoundingClientRect();
          const css = getComputedStyle(box);
          if ((bounds.width <= 1 || bounds.height <= 1) && css.overflow !== "visible") {
            screenReaderOnly = true;
            break;
          }
          if (box === cardRoot) break;
        }
        if (screenReaderOnly) continue;
        const scopeBox = root.getBoundingClientRect();
        if (
          rects.some((rect) => rect.left < scopeBox.left - 1 || rect.right > scopeBox.right + 1)
        ) {
          faults.push(`overruns ${(node.textContent ?? "").trim().slice(0, 40)}`);
        }
        for (
          let box: HTMLElement | null = parent;
          box !== null && cardRoot.contains(box);
          box = box.parentElement
        ) {
          const style = getComputedStyle(box);
          const bounds = box.getBoundingClientRect();
          const clamp = style.getPropertyValue("-webkit-line-clamp");
          if (clamp !== "" && clamp !== "none") faults.push(`clamp ${clamp}`);
          if (style.textOverflow === "ellipsis") faults.push("ellipsis");
          if (
            rects.some(
              (rect) =>
                (style.overflowX !== "visible" &&
                  (rect.left < bounds.left - 1 || rect.right > bounds.right + 1)) ||
                (style.overflowY !== "visible" &&
                  (rect.top < bounds.top - 1 || rect.bottom > bounds.bottom + 1))
            )
          )
            faults.push(`clipped ${(node.textContent ?? "").trim().slice(0, 40)}`);
          if (box === cardRoot) break;
        }
      }
      return [...new Set(faults)];
    });
  }

  async function readDecisionCard(
    scope: Locator,
    id: string,
    issue: string,
    question: string,
    state: "open" | "answered" | "long"
  ) {
    const own = card(scope, id);
    await expect(own).toBeVisible();
    const head = own.locator("[data-ask-card-head]").first();
    await expect(head.locator("[data-ask-kind]")).toHaveCount(1);
    await expect(head.locator("[data-ask-kind]")).toContainText("Question");
    await expect(
      head.locator("[data-ask-head-priority], [data-ask-priority]").first()
    ).toBeVisible();
    const issueUnit = scope
      .locator(`[data-issue-unit="${issue}"]`)
      .filter({ visible: true })
      .first();
    await expect(issueUnit).toBeVisible();
    await expect(issueUnit).toContainText(issue);
    await expect(issueUnit).toContainText(decisionIssueTitle);
    await expect(head.locator("[data-ask-head-status]").first()).toBeVisible();
    if (state !== "answered") {
      await expect(head.locator("[data-ask-head-urgency]").first()).toContainText(
        state === "open" ? /high/i : /low/i
      );
    }
    const words =
      state === "answered"
        ? own.getByText(question, { exact: true }).first()
        : own.locator("[data-ask-question]").first();
    await expect(words).toBeVisible();
    for (const paragraph of question.split("\n\n")) await expect(words).toContainText(paragraph);
    expect(await textCut(words), `${state}: question is not clipped`).toEqual([]);
    if (state !== "long") {
      for (const option of options)
        await expect(own.getByText(option.label, { exact: true }).first()).toBeVisible();
      const optionBox =
        state === "answered"
          ? own.getByRole("list", { name: "Options" })
          : own.getByRole("group", { name: "Answer options", exact: true });
      await expect(optionBox).toBeVisible();
      expect(await textCut(optionBox), `${state}: options are not clipped`).toEqual([]);
    }
    if (state === "open") {
      const thread = own.getByRole("region", { name: "Replies" });
      await expect(thread.getByText("3 replies", { exact: true })).toBeVisible();
      const earlier = own.getByRole("button", { name: /^Show \d+ earlier repl/ });
      const shown = await settledState("the three seeded replies", [
        ["collapsed", earlier],
        ["expanded", thread.getByText(replies[0], { exact: true })],
      ]);
      if (shown === "collapsed") await earlier.click();
      for (const reply of replies) {
        const text = own.getByText(reply, { exact: true });
        await expect(text).toBeVisible();
        expect(await textCut(text), "the reply is not clipped").toEqual([]);
      }
      await expect(thread).toBeVisible();
      await expect(own.locator("textarea[data-ask-answer]").first()).toBeVisible();
    } else if (state === "answered") {
      await expect(head.locator("[data-ask-state]").first()).toHaveText("Answered");
      const answer = own.getByText("The first floor holds.", { exact: true });
      await expect(answer).toBeVisible();
      expect(await textCut(answer), "the recorded answer is not clipped").toEqual([]);
      await expect(
        own.locator('[data-selected="true"]').filter({ hasText: "Buy the commitment now" }).first()
      ).toContainText("✓");
      await expect(own.getByRole("button", { name: "Change answer", exact: true })).toBeVisible();
      const reply = own.getByText("The settled floor is ready.", { exact: true });
      await expect(reply).toBeVisible();
      expect(await textCut(reply), "the settled reply is not clipped").toEqual([]);
      await expect(own.getByRole("button", { name: "Reply", exact: true })).toBeVisible();
    } else {
      await expect(own.locator("textarea[data-ask-answer]").first()).toBeVisible();
    }
  }

  const decisions = {
    seed: seedDecisions,
    async read({ page, scene }: DetailArgs<typeof seedDecisions>) {
      await holdReadMarks(page);
      for (const width of [1440, 390]) {
        await page.setViewportSize({ width, height: 900 });
        for (const item of [
          { id: scene.open, row: scene.open, question: openQuestion, state: "open" },
          {
            id: scene.answered,
            row: replyRowId(scene.answered),
            question: answeredQuestion,
            state: "answered",
          },
          { id: scene.long, row: scene.long, question: longQuestion, state: "long" },
        ] as const) {
          const pane = await openInbox(page, item.row);
          await readDecisionCard(pane, item.id, scene.issue, item.question, item.state);
        }
        // Check the same uncut cards in Decisions, including both answer controls.
        await page.goto(`/issues/${scene.issue}/decisions?issue_page=new`);
        await expect(nodeRows(page).first()).toBeVisible();
        for (const item of [
          { id: scene.open, question: openQuestion, state: "open" },
          { id: scene.answered, question: answeredQuestion, state: "answered" },
          { id: scene.long, question: longQuestion, state: "long" },
        ] as const) {
          const row = nodeRow(page, item.id).first();
          await expect(row).toBeVisible();
          await readDecisionCard(row, item.id, scene.issue, item.question, item.state);
        }
        const open = card(nodeRow(page, scene.open), scene.open);
        await open.locator("[data-ask-option]").first().click();
        await expect(open.getByRole("button", { name: "Answer", exact: true })).toBeVisible();
        const answered = card(nodeRow(page, scene.answered), scene.answered);
        await answered.getByRole("button", { name: "Change answer", exact: true }).click();
        await expect(answered.locator("textarea[data-ask-answer]").first()).toHaveValue(
          "The first floor holds."
        );
        await expect(
          answered.getByRole("button", { name: "Save answer", exact: true })
        ).toBeVisible();
      }
    },
  };

  const names = {
    askedBack: "Legion reviewer HAC-1196: the header and the ask card, reads",
    open: "Legion planner HAC-1196: the header and the ask cards, drawn",
  } as const;
  async function seedNames() {
    const back = { session_id: sessionIds.reviewer, title: names.askedBack, last_seen: Date.now() };
    const open = { session_id: sessionIds.planner, title: names.open, last_seen: Date.now() };
    await setLiveSessions([back, open]);
    expect(back.title.length).toBe(60);
    expect(open.title.length).toBe(60);
    const issue = await projectIssue("The ledger's agent names");
    const author = (session: { session_id: string; title: string }) => ({
      actor: {
        id: session.session_id,
        kind: "session" as const,
        origin: { session_title: session.title },
      },
      as: "agent" as const,
    });
    const askedBack = await createAsk(
      issue.key,
      { options, question: "Does the cap hold through the quarter?", urgency: "high" },
      author(back)
    );
    const waiting = await createAsk(
      issue.key,
      { options, question: openQuestion, urgency: "high" },
      author(open)
    );
    const unread = await createAsk(
      issue.key,
      { options, question: "Which offer holds through the quarter?", urgency: "high" },
      author(back)
    );
    for (const ask of [askedBack, unread]) {
      await createComment(issue.key, { ask_id: ask.id, body: "Which offer is still open?" });
      // Keep the original ask in Alice's drawer. For Dashboard's unread thread, follow
      // seedAskToday: Alice writes, hands the ask to Bob, then a session writes back.
      if (ask.id === unread.id) await handAskOn(ask.id, "bob");
      await createComment(
        issue.key,
        { ask_id: ask.id, body: "Checking the outstanding offer.", turn: "agent" },
        author(open)
      );
      await expect
        .poll(async () => {
          const read = await getAsk(ask.id);
          const latest = (read.replies ?? []).at(-1);
          return {
            state: read.ask.state,
            waiting: read.ask.waiting_on,
            author: latest?.author.id,
            turn: latest?.turn,
          };
        })
        .toEqual({ state: "open", waiting: "agent", author: open.session_id, turn: "agent" });
    }
    await handAskOn(waiting.id, "alice");
    // The unread route excludes open asks addressed to Alice even when it is the agent's turn.
    await expect
      .poll(async () => {
        const { rows } = await listMyReplies({ issue: issue.key, state: "unread" });
        return (rows ?? []).some(
          ({ kind, thread_id }) => kind === "ask" && thread_id === unread.id
        );
      })
      .toBe(true);
    return { issue: issue.key, askedBack: askedBack.id, open: waiting.id, unread: unread.id };
  }

  /** Every word's rectangles expose breaks and clipping, including breaks inside the issue key. */
  async function bylineReading(byline: Locator) {
    return byline.evaluate((root) => {
      const author = root.querySelector<HTMLElement>("[data-ask-asker-name]");
      const avatar = root.querySelector<HTMLElement>("[data-ask-avatar]");
      if (!author || !avatar) throw new Error("The byline lacks its author or avatar");
      const broken: string[] = [];
      const clipped: string[] = [];
      const lines = new Map<number, number>();
      const walker = document.createTreeWalker(author, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        for (const word of (node.textContent ?? "").matchAll(/\S+/gu)) {
          const range = document.createRange();
          range.setStart(node, word.index);
          range.setEnd(node, word.index + word[0].length);
          const rects = [...range.getClientRects()].filter(
            (rect) => rect.width > 0 && rect.height > 0
          );
          if (new Set(rects.map((rect) => Math.round(rect.top))).size > 1) broken.push(word[0]);
          for (const rect of rects) {
            const y = Math.round(rect.top);
            lines.set(y, Math.min(lines.get(y) ?? Infinity, rect.left));
            for (
              let at: HTMLElement | null = node.parentElement;
              at && root.contains(at);
              at = at.parentElement
            ) {
              const css = getComputedStyle(at);
              const box = at.getBoundingClientRect();
              if (
                css.textOverflow === "ellipsis" ||
                (css.getPropertyValue("-webkit-line-clamp") !== "none" &&
                  css.getPropertyValue("-webkit-line-clamp") !== "")
              )
                clipped.push(word[0]);
              if (
                css.overflowX !== "visible" &&
                (rect.left < box.left - 1 || rect.right > box.right + 1)
              )
                clipped.push(word[0]);
              if (
                css.overflowY !== "visible" &&
                (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)
              )
                clipped.push(word[0]);
              if (at === root) break;
            }
          }
        }
      }
      const sorted = [...lines].sort(([a], [b]) => a - b);
      return {
        broken,
        clipped,
        lineStarts: sorted.map(([, left]) => left),
        indent: avatar.getBoundingClientRect().left + 28,
      };
    });
  }

  async function readNames(own: Locator, askId: string, asker: string, askedOf?: string) {
    await expect(own).toBeVisible();
    const byline = own.locator("[data-ask-byline]").first();
    const author = byline.locator("[data-ask-asker-name]").first();
    await expect(author).toBeVisible();
    await expect(author).toContainText(asker);
    await expect(byline.getByRole("button", { name: asker, exact: true })).toBeVisible();
    // The named control is visible; word rectangles are the measurement this row asserts.
    const read = await bylineReading(byline);
    expect(read.broken, "no word or issue key breaks").toEqual([]);
    expect(read.clipped, "the asker's name is never clipped or ellipsized").toEqual([]);
    expect(read.lineStarts.length).toBeGreaterThan(0);
    for (const left of read.lineStarts) expect(Math.abs(left - read.indent)).toBeLessThanOrEqual(1);
    if (askedOf === undefined) return { wrapped: read.lineStarts.length > 1, cut: false };
    const chip = own
      .getByTestId(`turn-${askId}`)
      .locator(`[data-agent-name="${sessionIds.planner}"]`);
    await expect(chip).toHaveCount(1);
    await expect(chip).toBeVisible();
    await expect(chip.getByRole("link", { name: askedOf, exact: true })).toBeVisible();
    const readChip = await chip.evaluate((node) => {
      const run = node.querySelector<HTMLElement>("[data-name-cut]");
      const ellipsis = run?.querySelector<HTMLElement>("[aria-hidden='true']");
      if (!run || !ellipsis) throw new Error("The Asked of name has no whole-word run");
      const walker = document.createTreeWalker(run, NodeFilter.SHOW_TEXT);
      const tops: number[] = [];
      const partialWords: string[] = [];
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        for (const word of (text.textContent ?? "").matchAll(/\S+/gu)) {
          const range = document.createRange();
          range.setStart(text, word.index);
          range.setEnd(text, word.index + word[0].length);
          for (const rect of range.getClientRects()) {
            if (rect.width <= 0) continue;
            tops.push(rect.top);
            let left = -Infinity;
            let right = Infinity;
            let hidden = false;
            for (
              let at = text.parentElement;
              at && !at.hasAttribute("data-ask-card");
              at = at.parentElement
            ) {
              const css = getComputedStyle(at);
              if (css.clipPath === "inset(50%)") {
                hidden = true;
                break;
              }
              const bounds = at.getBoundingClientRect();
              if (css.overflowX !== "visible" && bounds.width > 1) {
                left = Math.max(left, bounds.left);
                right = Math.min(right, bounds.right);
              }
            }
            if (
              !hidden &&
              rect.right > left &&
              rect.left < right &&
              (rect.left < left - 1 || rect.right > right + 1)
            )
              partialWords.push(word[0]);
          }
        }
      }
      const style = getComputedStyle(run);
      tops.sort((a, b) => a - b);
      const lines = tops.filter(
        (top, index) => index === 0 || top - (tops[index - 1] ?? 0) > 6
      ).length;
      const cut = run.scrollWidth > run.clientWidth + 1;
      const runBounds = run.getBoundingClientRect();
      const mark = ellipsis.getBoundingClientRect();
      return {
        lines,
        partialWords,
        text: node.textContent,
        nowrap: style.whiteSpace,
        cut,
        ellipsisVisible:
          getComputedStyle(ellipsis, "::before").content === '"…"' &&
          ellipsis.checkVisibility({ visibilityProperty: true }) &&
          mark.width > 0 &&
          mark.left >= runBounds.left - 1 &&
          mark.right <= runBounds.right + 1,
      };
    });
    expect(readChip.text).toContain(askedOf);
    expect(
      readChip.partialWords,
      "the cut agent name does not show part of a word or issue key"
    ).toEqual([]);
    expect(readChip.lines).toBe(1);
    expect(["nowrap", "pre"]).toContain(readChip.nowrap);
    expect(readChip.ellipsisVisible, "the cut name visibly ends in an ellipsis").toBe(readChip.cut);
    return { wrapped: read.lineStarts.length > 1, cut: readChip.cut };
  }

  const namesCase = {
    seed: seedNames,
    async read({ page, scene }: DetailArgs<typeof seedNames>) {
      await page.setViewportSize({ width: 390, height: 900 });
      await holdReadMarks(page);
      const readings: { wrapped: boolean; cut: boolean }[] = [];
      for (const [id, name, turn] of [
        [scene.askedBack, names.askedBack, names.open],
        [scene.open, names.open, undefined],
      ] as const) {
        const pane = await openInbox(page, id);
        readings.push(await readNames(card(pane, id), id, name, turn));
      }
      await page.goto(`/issues/${scene.issue}?issue_page=new`);
      // Wait for the new issue frame, then use the shell's Inbox shortcut from outside its fields.
      await expect(page.getByRole("heading", { name: "The ledger's agent names" })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press("i");
      await expect(drawer(page)).toBeVisible();
      const drawerRow = await openDrawerRow(page, scene.askedBack);
      readings.push(
        await readNames(
          card(drawerRow, scene.askedBack),
          scene.askedBack,
          names.askedBack,
          names.open
        )
      );
      expect(
        readings.some((reading) => reading.wrapped),
        "the seed exercises a wrapped asker name"
      ).toBe(true);
      expect(
        readings.some((reading) => reading.cut),
        "the seed exercises a cut agent turn"
      ).toBe(true);

      await page.goto(`/issues/${scene.issue}/threads/${scene.askedBack}?issue_page=new`);
      await readNames(
        card(page.locator(`[data-thread-record="${scene.askedBack}"]`), scene.askedBack),
        scene.askedBack,
        names.askedBack,
        names.open
      );
      await page.goto(`/issues/${scene.issue}/conversation`);
      for (const [id, name, turn] of [
        [scene.askedBack, names.askedBack, names.open],
        [scene.open, names.open, undefined],
      ] as const) {
        await readNames(card(page.locator(`[data-turn="ask:${id}"]`), id), id, name, turn);
      }
      await page.goto(`/issues/${scene.issue}/dashboard`);
      await readNames(
        card(page.locator(dashboardAskRow(scene.open)), scene.open),
        scene.open,
        names.open
      );
      await readNames(
        card(page.locator(dashboardAskRow(scene.unread, "thread")), scene.unread),
        scene.unread,
        names.askedBack,
        names.open
      );
    },
  };

  async function seedDrawer() {
    const issue = await projectIssue("Four drawer questions");
    const questions = ["Which image?", "Which mirror?", "Which window?", "Which floor?"];
    const asks = [];
    for (const question of questions) {
      const ask = await createAsk(issue.key, { question }, writer);
      asks.push({ id: ask.id, question });
    }
    return { issue: issue.key, asks };
  }
  const drawerCase = {
    seed: seedDrawer,
    async read({ page, scene }: DetailArgs<typeof seedDrawer>, width: number, touch: boolean) {
      await page.setViewportSize({ width, height: 900 });
      await page.goto(`/issues/${scene.issue}`);
      const trigger = peekTrigger(page);
      if (touch) await trigger.tap();
      else await trigger.click();
      const panel = drawer(page);
      await expect(panel).toBeVisible();
      expect(scene.asks).toHaveLength(4);
      const shownRows = panel.locator("[data-inbox-row]");
      await expect(shownRows).toHaveCount(4);
      // All four rows are drawn; the second row is chosen from the visible order.
      const secondId = await shownRows.nth(1).getAttribute("data-inbox-row");
      const second = scene.asks.find((item) => item.id === secondId);
      if (!second) throw new Error("The second drawer row is not a seeded question");
      const row = (id: string) => panel.locator(`[data-inbox-row="${id}"]`).first();
      const check = (item: { id: string; question: string }) => row(item.id).getByRole("checkbox");
      const openTarget = row(second.id).locator("time").first();
      if (touch) await openTarget.tap();
      else await openTarget.click();
      await expect(card(row(second.id), second.id)).toBeVisible();
      await expect(row(second.id).getByRole("checkbox")).toHaveCount(0);
      for (const item of scene.asks.filter((ask) => ask.id !== second.id)) {
        const mark = check(item);
        if (!touch) await row(item.id).hover();
        if (touch) await mark.tap();
        else await mark.click();
        await expect(mark).toHaveAccessibleName(
          new RegExp(`^Select .+: ${item.question.replace("?", "\\?")}$`)
        );
        await expect(mark).toBeChecked();
        await expect(panel.getByText("1 selected", { exact: true })).toBeVisible();
        if (touch) await mark.tap();
        else await mark.click();
        await expect(mark).not.toBeChecked();
      }
      const collapse = row(second.id).locator("[data-byline-asked]").first();
      if (touch) await collapse.tap();
      else await collapse.click();
      if (!touch) await row(second.id).hover();
      if (touch) await check(second).tap();
      else await check(second).click();
      await expect(check(second)).toHaveAccessibleName(
        new RegExp(`^Select .+: ${second.question.replace("?", "\\?")}$`)
      );
      await expect(check(second)).toBeChecked();
      await expect(panel.getByText("1 selected", { exact: true })).toBeVisible();
    },
  };

  async function seedPhoneIssue() {
    const title = "Ledger window";
    const issue = await projectIssue(title);
    const ask = await createAsk(issue.key, { question: "Does the window hold?" }, writer);
    return { id: ask.id, key: issue.key, title };
  }
  const phoneIssue = {
    seed: seedPhoneIssue,
    async read({ page, scene }: DetailArgs<typeof seedPhoneIssue>) {
      await page.setViewportSize({ width: 390, height: 900 });
      await openInbox(page, scene.id);
      const strip = readingView(page).locator("[data-inbox-reading-bar]");
      const issue = strip.locator("[data-issue-unit]");
      await expect(issue).toHaveCount(1);
      await expect(issue).toBeVisible();
      await expect(issue).toContainText(scene.key);
      await expect(issue).toContainText(scene.title);
      await expect(issue).toHaveAccessibleName(new RegExp(`${scene.key}.*${scene.title}`));
      await expect(card(inboxPane(page), scene.id).locator("[data-issue-unit]")).toHaveCount(0);
    },
  };
  return { decisions, drawerCase, namesCase, phoneIssue, threads };
}

export function cardHeadDetailLiveChecks() {
  return {
    async writeDecisionAnswers(page: Page) {
      const issue = await projectIssue("The ledger's decisions write their answers");
      for (const width of [1440, 390]) {
        const open = await createAsk(
          issue.key,
          {
            options,
            question: `Which new floor should the mirror take at ${width}?`,
            urgency: "high",
          },
          writer
        );
        const answered = await createAsk(
          issue.key,
          { options, question: `Which recorded floor should change at ${width}?`, urgency: "med" },
          writer
        );
        await answerAsk(answered.id, {
          expected_edited_at: null,
          selected: ["Buy the commitment now"],
          text: "The original floor holds.",
        });
        await page.setViewportSize({ width, height: 900 });
        await page.goto(`/issues/${issue.key}/decisions?issue_page=new`);
        await expect(nodeRows(page).first()).toBeVisible();
        const openRow = nodeRow(page, open.id).first();
        await expect(openRow, `the open question is a Decisions row at ${width}`).toBeVisible();
        const openCard = card(openRow, open.id);
        await expect(openCard).toBeVisible();
        await openCard.getByText("Hold until offers settle", { exact: true }).first().click();
        const answer = `The new floor holds at ${width}.`;
        await openCard.locator("textarea[data-ask-answer]").first().fill(answer);
        await openCard.getByRole("button", { name: "Answer", exact: true }).click();
        await expect.poll(async () => (await getAsk(open.id)).ask.answer?.text).toBe(answer);
        expect((await getAsk(open.id)).ask.answer?.selected).toEqual(["Hold until offers settle"]);
        await expect(openRow).toContainText(answer);

        const answeredRow = nodeRow(page, answered.id).first();
        await expect(
          answeredRow,
          `the answered question is a Decisions row at ${width}`
        ).toBeVisible();
        const answeredCard = card(answeredRow, answered.id);
        await answeredCard.getByRole("button", { name: "Change answer", exact: true }).click();
        const field = answeredCard.locator("textarea[data-ask-answer]").first();
        await expect(field).toHaveValue("The original floor holds.");
        await answeredCard.getByText("Hold until offers settle", { exact: true }).first().click();
        const changed = `The changed floor holds at ${width}.`;
        await field.fill(changed);
        await answeredCard.getByRole("button", { name: "Save answer", exact: true }).click();
        await expect.poll(async () => (await getAsk(answered.id)).ask.answer?.text).toBe(changed);
        expect((await getAsk(answered.id)).ask.answer?.selected).toEqual([
          "Hold until offers settle",
        ]);
        await expect(answeredRow).toContainText(changed);
      }
    },
  };
}
