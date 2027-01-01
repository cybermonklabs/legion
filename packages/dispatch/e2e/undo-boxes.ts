import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { COMPOSER_WORDS } from "../web/src/features/conversation/composer-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  createAsk,
  createIssue,
  createProject,
  getArtifact,
  patchIssue,
  requestApproval,
} from "./api";
import { expectHosted } from "./ask-blocks-rows";
import { selectWords } from "./ask-card";
import { documentEditor, indexedBlockAsk } from "./editor";
import { askCard, inboxPane } from "./inbox-pane";
import { asSession, holdReadMarks, openThread, seedAskThread } from "./inbox-threads";
import { OPEN_QUESTION_BLOCK_ID, requirementBlockId, specDocument } from "./issue-layout-seed-text";
import { viewportAt } from "./issue-page";
import { focusRow, openIssue } from "./issue-page-g";
import { composerField, composerForm } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { highlightedRow, refPicker } from "./ref-picker";
import { expect, type Locator, type Page } from "./test";
import { chords, liveComposer, pressKey, type Reading, reading } from "./undo-reading";
import { readIssue } from "./undo-reads";
import { type ClaimedRun, type InputTimes, inputClock } from "./undo-timing";
import { type ListBox, listBox } from "./undo-writing";
import { OFF_ISSUE_PERSON, SESSION, seedWritingBoxes } from "./writing-boxes";

export async function broadcastBox(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto("/agents");
  await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
  const region = page.getByRole("region", { name: "Broadcast" });
  return region.getByRole("textbox", { name: "Broadcast message" });
}

export async function approvalReasonBox(page: Page): Promise<Locator> {
  const world = await seedWritingBoxes();
  await requestApproval(world.spec, {}, asSession(SESSION));
  await page.goto(`/issues/${world.host}`);
  await page.getByRole("button", { name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  return dialog.getByRole("textbox", { name: "Reason" });
}

export async function liveComposerBox(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  return liveComposer(page);
}

export async function refusedLiveComposer(page: Page): Promise<Locator> {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const composer = page.getByTestId("agent-composer");
  await composer.getByRole("button", { exact: true, name: "Send" }).click({ force: true });
  await expect(composer.getByTestId("agent-composer-hint")).toHaveText("Type a message first.");
  return liveComposer(page);
}

export async function refusedIssueComposer(page: Page): Promise<Locator> {
  const world = await seedWritingBoxes();
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${world.host}/conversation`);
  const field = composerField(page);
  await expect(field).toBeVisible();
  const form = composerForm(page);
  const send = form.getByRole("button", { exact: true, name: "Send" });
  await send.click({ force: true });
  const line = form.getByText(COMPOSER_WORDS.refusals.empty, { exact: true });
  await expect(line).toBeVisible();
  await expect(line).not.toHaveClass(/\bsr-only\b/);
  await expect(send).toHaveAccessibleDescription(COMPOSER_WORDS.refusals.empty);
  return field;
}

const EMPTY_ANSWER_REFUSAL = "Write your answer first.";
const EMPTY_DRAFT_REFUSAL = "Write something first.";
const ASK_OPTIONS = [{ label: "Ship" }, { label: "Hold" }];

interface AskSend {
  readonly button: Locator;
  readonly card: Locator;
  readonly field: Locator;
  readonly reason: string;
}

async function askSend(
  page: Page,
  send: "Answer over options" | "free-text Answer" | "Reply on an open ask" | "Reply"
): Promise<AskSend> {
  const issue = await readIssue("Refused sends");
  if (send === "Reply") {
    const id = await seedAskThread(issue, "Ship the replay change?", "Shipping it tonight.");
    const card = (await openThread(page, id)).locator(`article[data-ask-card="${id}"]`);
    await expect(card.getByTestId(`thread-${id}`)).toBeVisible();
    const foot = card.locator("[data-held-foot]");
    return {
      button: foot.getByRole("button", { exact: true, name: "Reply" }),
      card: foot,
      field: foot.getByRole("textbox", { exact: true, name: "Reply" }),
      reason: EMPTY_DRAFT_REFUSAL,
    };
  }
  const options = send === "free-text Answer" ? undefined : ASK_OPTIONS;
  const ask = await createAsk(issue, { options, question: "Which way does it go?" }, asSession());
  await holdReadMarks(page);
  await page.goto("/");
  const card = await askCard(page, ask.id);
  await expect(card.locator("[data-ask-option]")).toHaveCount(options?.length ?? 0);
  if (send === "Answer over options") {
    await card.getByRole("radio", { exact: true, name: "Other" }).check();
  }
  const button = card.locator(
    send === "Reply on an open ask" ? "[data-ask-reply]" : "[data-ask-action]"
  );
  await expect(button).toHaveText(send === "Reply on an open ask" ? "Reply" : "Answer");
  return {
    button,
    card,
    field: card.locator("[data-ask-answer]"),
    reason: send === "Reply on an open ask" ? EMPTY_DRAFT_REFUSAL : EMPTY_ANSWER_REFUSAL,
  };
}

export function refusedAskBox(
  send: "Answer over options" | "Reply on an open ask" | "Reply"
): (page: Page) => Promise<Locator> {
  return async (page) => {
    const { button, card, field, reason } = await askSend(page, send);
    await button.focus();
    await button.scrollIntoViewIfNeeded();
    await button.click({ force: true });
    await expect(button).toBeFocused();
    const line = card.getByText(reason, { exact: true });
    await expect(line).toBeVisible();
    await expect(line).not.toHaveClass(/\bsr-only\b/);
    return field;
  };
}

export async function freeTextAnswerBox(page: Page): Promise<Locator> {
  const { button, field, reason } = await askSend(page, "free-text Answer");
  await expect(button).toHaveAccessibleDescription(reason);
  return field;
}

export async function sharedAnswerBoxes(
  page: Page
): Promise<{ readonly other: Locator; readonly typed: Locator }> {
  const world = await seedWritingBoxes();
  await page.setViewportSize(viewportAt(1440));
  await page.goto(`/issues/${world.host}/conversation`);
  const typed = page
    .locator(`[data-turn="ask:${world.ask}"]`)
    .getByTestId(`ask-${world.ask}`)
    .locator("[data-ask-answer]");
  const other = page
    .getByTestId("margin-sheet")
    .locator(`[data-margin-item="${world.ask}"][data-margin-section="needs-you"]`)
    .getByTestId(`ask-${world.ask}`)
    .locator("[data-ask-answer]");
  for (const box of [typed, other]) {
    await expect(box).toHaveCount(1);
    await expect(box).toBeVisible();
    await expect(box).toHaveValue("");
  }
  return { other, typed };
}

export async function stagedAnswerBox(page: Page): Promise<Locator> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: specDocument({ openQuestion: true, requirements: 3, summary: false }),
    title: "Staged answer",
  });
  await patchIssue(issue.key, { assignee: "alice" });
  const ask = (await indexedBlockAsk(issue.key, OPEN_QUESTION_BLOCK_ID)).id;
  const { slug } = await getArtifact(issue.primary_artifact_id);
  await withIssuePage(page.context(), "alice");
  await openIssue(page, issue.key);
  const row = await focusRow(page, blockNodeId(slug, requirementBlockId(3)));
  await page.keyboard.press("Enter");
  const editable = row.locator('[contenteditable="true"]').first();
  await expect(editable).toBeVisible();
  const field = editable
    .locator(`[data-dispatch-ask-block="${OPEN_QUESTION_BLOCK_ID}"]`)
    .getByTestId(`ask-${ask}`)
    .locator("[data-ask-answer]");
  await expect(field).toHaveValue("");
  await field.click();
  return field;
}

export const SHARED_RUNS: readonly ClaimedRun[] = [
  [0, 2],
  [4, 5],
  [8, 14],
];

export async function sharedDraftKeys(
  page: Page
): Promise<{ readonly inputs: InputTimes; readonly typed: readonly Reading[] }> {
  const { other, typed } = await sharedAnswerBoxes(page);
  const { undo } = await chords(page);
  const keys = [
    ..."abc",
    "End",
    ..."Ze",
    undo,
    undo,
    ..."abc",
    "Backspace",
    "Backspace",
    "Backspace",
    "x",
    undo,
    undo,
    undo,
    undo,
  ];
  await typed.focus();
  const clock = await inputClock(typed);
  const inputs: number[][] = [];
  const steps: { focused: boolean; key: string; other: string; typed: Reading }[] = [];
  for (const key of keys) {
    await pressKey(page, key);
    const { made, ...step } = await typed.or(other).evaluateAll((boxes, { node, times }) => {
      const peer = boxes.find((box) => box !== node);
      if (boxes.length !== 2 || !boxes.includes(node) || !(peer instanceof HTMLTextAreaElement)) {
        throw new Error("The card's box and the margin's box are not the two boxes drawn");
      }
      if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      return {
        focused: node.ownerDocument.activeElement === node,
        made: times.splice(0),
        other: peer.value,
        typed: { end: node.selectionEnd, start: node.selectionStart, value: node.value },
      };
    }, clock);
    inputs.push(made);
    steps.push({ ...step, key });
  }
  await clock.evaluate(({ stop }) => stop());
  await clock.dispose();
  expect(steps.filter((step) => !step.focused || step.other !== step.typed.value)).toEqual([]);
  return { inputs, typed: steps.map((step) => step.typed) };
}

export const BEFORE_QUOTE = "Ship it.  ";

interface QuoteBox {
  readonly open: () => Promise<Locator>;
  readonly quoted: string;
  readonly source: Locator;
  readonly toggle?: Locator;
  readonly words: string;
}

export async function quoteBox(
  page: Page,
  box: "comment reply" | "ask reply" | "message reply" | "ask answer"
): Promise<QuoteBox> {
  const world = await seedWritingBoxes();
  page.on("dialog", (dialog) => void dialog.accept());
  const conversation = `/issues/${world.host}/conversation`;
  let reached: Omit<QuoteBox, "quoted">;
  if (box === "comment reply") {
    const turn = page.locator(`[data-turn="comment:${world.comment}"]`);
    reached = {
      open: async () => {
        await page.goto(conversation);
        await turn.getByRole("button", { exact: true, name: "Expand thread" }).click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn,
      words: "A thread to answer.",
    };
  } else if (box === "ask reply") {
    const words = "Hold it a day.";
    const ask = await seedAskThread(world.host, "Which build ships first?", words);
    const turn = page.locator(`[data-turn="ask:${ask}"]`);
    const toggle = turn.getByRole("button", { exact: true, name: "Write a reply" });
    reached = {
      open: async () => {
        await page.goto(conversation);
        await toggle.click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn.locator("[data-ask-thread]"),
      toggle,
      words,
    };
  } else if (box === "message reply") {
    await withIssuePage(page.context(), "alice");
    const record = page.locator(`[data-thread-record="${world.message}"]`);
    reached = {
      open: async () => {
        await page.goto(`/issues/${world.host}/threads/${world.message}`);
        return record.locator('[data-thread-box="foot"] textarea');
      },
      source: record,
      words: "The session answers it.",
    };
  } else {
    reached = {
      open: async () => {
        await page.goto("/");
        return (await askCard(page, world.ask)).locator("[data-ask-answer]");
      },
      source: inboxPane(page).getByTestId(`ask-${world.ask}`).locator("[data-ask-question]"),
      words: "Which way does it go?",
    };
  }
  return { ...reached, quoted: `${BEFORE_QUOTE.trimEnd()}\n\n> ${reached.words}\n\n` };
}

export async function selectToQuote(
  page: Page,
  { source, words }: { readonly source: Locator; readonly words: string }
): Promise<void> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
  await selectWords(source, words);
  await expect(page.locator("[data-selection-bar]")).toBeVisible();
}

export async function pressQuote(page: Page, field: Locator, value: string): Promise<Reading> {
  await page.keyboard.press("q");
  await expect(field).toHaveValue(value);
  await expect(field).toBeFocused();
  return reading(field);
}

export const TWO_ITEMS = "- one\n- two";

export async function selectedListItem(
  page: Page,
  direction: "backward" | "forward"
): Promise<Locator> {
  const field = await listBox(page, "comment");
  await field.focus();
  await field.pressSequentially("- one");
  await page.keyboard.press("Enter");
  await field.pressSequentially("two");
  await expect(field).toHaveValue(TWO_ITEMS);
  if (direction === "backward") {
    for (let key = 0; key < 3; key += 1) await page.keyboard.press("Shift+ArrowLeft");
  } else {
    for (let key = 0; key < 3; key += 1) await page.keyboard.press("ArrowLeft");
    for (let key = 0; key < 3; key += 1) await page.keyboard.press("Shift+ArrowRight");
  }
  return field;
}

export const PERSON_TRIGGER = `@${OFF_ISSUE_PERSON}`;

export async function triggerBeforeText(page: Page, box: ListBox, after: string): Promise<Locator> {
  const field = await listBox(page, box);
  await field.pressSequentially(after);
  await field.press("Home");
  await field.pressSequentially(PERSON_TRIGGER);
  const highlighted = highlightedRow(refPicker(page));
  await expect(highlighted).toHaveAttribute("data-ref-kind", "person");
  await expect(highlighted).toContainText(OFF_ISSUE_PERSON);
  return field;
}

export async function otherAnswer(
  page: Page
): Promise<{ readonly field: Locator; readonly other: Locator }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture("ask-taking-several-answers").markdown,
    title: "Clear Other",
  });
  await indexedBlockAsk(issue.key, "checks");
  await page.setViewportSize({ height: 900, width: 1280 });
  await page.goto(`/issues/${issue.key}`);
  const hosted = await expectHosted(
    documentEditor(page).locator('[data-dispatch-ask-block="checks"]')
  );
  const field = hosted.locator("[data-ask-answer]");
  await expect(field).toHaveValue("");
  return { field, other: hosted.getByRole("checkbox", { exact: true, name: "Other" }) };
}
