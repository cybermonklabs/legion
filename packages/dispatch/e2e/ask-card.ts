import type { Actor, Ask, AskOption, AskUrgency } from "@legion/contracts";
import { expect, type Locator, type Page, test } from "@playwright/test";
import { type FakeSession, getSentMessages } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getArtifactText,
  getAsk,
} from "./api";
import { itemOf, waitingOf } from "./dashboard-support";
import { blockId, indexedBlockAsk, setSheet } from "./editor";
import type { FakeModelRule } from "./fake-model";
import { modelRequests } from "./fake-model-helpers";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, inboxRow } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { ONE_PIXEL_PNG } from "./one-pixel-png";

export const REWRITE_DEFINE_MODEL = "stand-in-rewrite-define";

export const REWRITE_PROMPT = "You write a text again for its reader.";
export const DEFINE_PROMPT = "You define words for a reader.";

export const PROJECT = "DEMO";

export const TESTER: FakeSession = {
  capabilities: ["btw", "aside", "steer"],
  roles: [],
  session_id: "legion-demo-demo-1-tester",
  title: "DEMO-1 tester",
};
export const tester: Actor = { id: TESTER.session_id, kind: "session" };
export const asTester = { actor: tester, as: "agent" as const };

export const FIRST_LINE = "Finding from legion-demo-demo-1-tester";
export const QUESTION = "Should the flip audit run before the ledger moves?";
export const REWRITTEN = "Run the flip audit first, or move the ledger first and audit after?";
export const RUN_LINK = "https://ci.example.test/runs/7";
export const REF_LINE = `Ref: dispatch://${PROJECT}-1`;
export const PICTURE_LINE = `![Flip rate](data:image/png;base64,${ONE_PIXEL_PNG})`;

export function fixtureQuestion(question = QUESTION): string {
  return [FIRST_LINE, question, `The run that found it: ${RUN_LINK}`, REF_LINE, PICTURE_LINE].join(
    "\n"
  );
}

export const OPTIONS: readonly AskOption[] = [
  { description: "Audit before the move.", label: "Run it first" },
  { description: "Audit after the move.", label: "Move first" },
];

export const DEFINING_PARAGRAPH =
  "The flip audit compares each ledger row with its mirror before a move.";
const SPEC = `# Flip audit\n\n${DEFINING_PARAGRAPH}\n`;

export const BLOCK = "flip-order";
export const MARKUP_OPTION_LINE = "- Move first: Audit **after** the move.";
function blockSpec(question: string): string {
  return `${SPEC}\n:::ask{#${BLOCK} urgency="high" multiple="false"}\n${fixtureQuestion(question)}\n\n- Run it first: Audit before the move.\n${MARKUP_OPTION_LINE}\n:::\n`;
}

export type Surface =
  | "inbox row"
  | "reading pane"
  | "reply thread"
  | "conversation"
  | "margin"
  | "decision block"
  | "dashboard tab"
  | "thread record";

export const SURFACES: readonly Surface[] = [
  "inbox row",
  "reading pane",
  "reply thread",
  "conversation",
  "margin",
  "decision block",
];

export const ISSUE_PAGE_SURFACES: readonly Surface[] = ["dashboard tab", "thread record"];

export interface Seeded {
  readonly askId: string;
  readonly issueKey: string;
  readonly artifactId: string;
}

export async function seedProject(): Promise<void> {
  await createProject({ default_assignee: "alice", key: PROJECT, name: "Demo" });
}

export async function seedSurface(
  surface: Surface,
  {
    askerTitle,
    askerToken,
    multiple = false,
    options = OPTIONS,
    question = QUESTION,
    title = "Flip audit",
    urgency = "high",
  }: {
    askerTitle?: string;
    askerToken?: string;
    multiple?: boolean;
    options?: readonly AskOption[];
    question?: string;
    title?: string;
    urgency?: AskUrgency;
  } = {}
): Promise<Seeded> {
  const stamped =
    askerTitle === undefined
      ? asTester
      : {
          ...asTester,
          actor: { ...tester, origin: { ...tester.origin, session_title: askerTitle } },
        };
  const asker = askerToken === undefined ? stamped : { ...stamped, token: askerToken };
  if (surface === "decision block") {
    const issue = await createIssue(
      { assignee: "alice", force: true, project: PROJECT, spec: blockSpec(question), title },
      asker
    );
    const ask = await indexedBlockAsk(issue.key, BLOCK);
    return { artifactId: issue.primary_artifact_id, askId: ask.id, issueKey: issue.key };
  }
  const issue = await createIssue({
    assignee: surface === "reply thread" ? "bob" : "alice",
    force: true,
    project: PROJECT,
    spec: SPEC,
    title,
  });
  const ask = await createAsk(
    issue.key,
    {
      ...(surface === "margin" ? { anchor: { artifact: "spec", quote: "mirror" } } : {}),
      multiple,
      options: [...options],
      question: fixtureQuestion(question),
      urgency,
    },
    asker
  );
  if (surface === "reply thread") {
    await createComment(issue.key, { ask_id: ask.id, body: "Which ledger do you mean?" });
    await createComment(issue.key, { ask_id: ask.id, body: "The main ledger." }, asker);
  }
  return { artifactId: issue.primary_artifact_id, askId: ask.id, issueKey: issue.key };
}

export interface Hand {
  readonly card: Locator;
  readonly frame: Locator;
  readonly question: Locator;
  readonly grab: () => Promise<void>;
}

export type SurfaceScreen = "desktop" | "phone";

export async function openSurface(
  page: Page,
  surface: Surface,
  seeded: Seeded,
  screen: SurfaceScreen = "desktop",
  { width = 1440 }: { width?: number } = {}
): Promise<Hand> {
  const { askId, issueKey } = seeded;
  if (screen === "desktop") await page.setViewportSize({ height: 900, width });
  const cardSelector = `[data-ask-card="${askId}"]`;
  const drawn = (card: Locator) =>
    expect(card, `the ${surface} draws the question's card on the ${screen}`).toBeVisible();
  const focusOption = (card: Locator) => async () => {
    const option = card.locator("[data-ask-option]").first();
    await option.focus();
    await expect(option).toBeFocused();
  };
  const ownHand = (card: Locator): Hand => ({
    card,
    frame: card,
    grab: focusOption(card),
    question: card.locator("[data-ask-question]"),
  });
  switch (surface) {
    case "inbox row": {
      await page.goto("/agents");
      await peekTrigger(page).click();
      const card = drawer(page).locator(`[data-inbox-row="${askId}"] ${cardSelector}`);
      await drawn(card);
      return ownHand(card);
    }
    case "reading pane": {
      await page.goto(`/?item=${askId}`);
      const row = inboxRow(page, askId);
      const card = inboxPane(page).locator(cardSelector);
      await drawn(card);
      if (screen === "phone") return ownHand(card);
      await expect(row).toHaveAttribute("data-inbox-selected", "true");
      const grab = async () => {
        await row.focus();
        await expect(row).toBeFocused();
      };
      return { card, frame: card, grab, question: card.locator("[data-ask-question]") };
    }
    case "reply thread": {
      await page.goto(`/?item=reply:${askId}`);
      const card = inboxPane(page).locator(cardSelector);
      await drawn(card);
      return ownHand(card);
    }
    case "conversation": {
      await page.goto(`/issues/${issueKey}/conversation`);
      const card = page.locator(`[data-turn] ${cardSelector}`);
      await drawn(card);
      return ownHand(card);
    }
    case "margin": {
      await page.goto(`/issues/${issueKey}/spec`);
      if (screen === "phone") await setSheet(page, test.info().project.name, true);
      const card = page.locator(`[data-margin-item="${askId}"] ${cardSelector}`);
      await drawn(card);
      return ownHand(card);
    }
    case "decision block": {
      await page.goto(`/issues/${issueKey}/spec`);
      const frame = page
        .locator('[data-proof-block-type="ask"]')
        .filter({ has: page.locator(cardSelector) });
      const card = frame.locator(cardSelector);
      await drawn(card);
      return {
        card,
        frame,
        grab: focusOption(card),
        question: frame.locator("[data-proof-block-content]"),
      };
    }
    case "dashboard tab": {
      await page.goto(`/issues/${issueKey}/dashboard`);
      const item = itemOf(waitingOf(page.locator("#issue-dashboard-panel")), {
        id: askId,
        kind: "question",
      });
      const card = item.locator("[data-ask-body]");
      await drawn(card);
      return ownHand(card);
    }
    case "thread record": {
      await withIssuePage(page.context(), "alice");
      await page.goto(`/issues/${issueKey}/threads/${askId}`);
      const card = page.locator(
        `[data-thread-record="${askId}"] [data-thread-entry="${askId}"] [data-ask-body]`
      );
      await drawn(card);
      return ownHand(card);
    }
  }
}

export function badgeOf(frame: Locator): Locator {
  return frame.locator("[data-ask-rewrite]");
}

export function badgeTipOf(frame: Locator): Locator {
  return badgeOf(frame).locator("[title]");
}

export async function selectWords(scope: Locator, words: string): Promise<void> {
  await expect(scope).toContainText(words);
  await scope.evaluate((root, wanted) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const at = node.textContent?.indexOf(wanted) ?? -1;
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + wanted.length);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      return;
    }
    throw new Error(`no text under the scope holds ${JSON.stringify(wanted)}`);
  }, words);
}

export async function tapWords(scope: Locator, words: string): Promise<void> {
  await expect(scope).toContainText(words);
  const position = await scope.evaluate((root, wanted) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const at = node.textContent?.indexOf(wanted) ?? -1;
      if (at < 0) continue;
      const range = document.createRange();
      range.setStart(node, at);
      range.setEnd(node, at + wanted.length);
      const [line] = range.getClientRects();
      if (line === undefined) break;
      const box = root.getBoundingClientRect();
      return { x: line.left + line.width / 2 - box.left, y: line.top + line.height / 2 - box.top };
    }
    throw new Error(`no drawn text under the scope holds ${JSON.stringify(wanted)}`);
  }, words);
  await scope.tap({ position });
}

export async function selectJoinedWords(scope: Locator, words: string): Promise<void> {
  await scope.evaluate((root, wanted) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const runs: { node: Node; start: number; end: number }[] = [];
    let text = "";
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const start = text.length;
      text += node.textContent ?? "";
      runs.push({ end: text.length, node, start });
    }
    const pattern = wanted
      .trim()
      .split(/\s+/u)
      .map((word) => word.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&"))
      .join("\\s+");
    const found = new RegExp(pattern, "u").exec(text);
    const index = found?.index ?? -1;
    const end = index + (found?.[0].length ?? 0);
    const first = runs.find((run) => run.start <= index && index < run.end);
    const last = runs.find((run) => run.start < end && end <= run.end);
    if (found === null || first === undefined || last === undefined) {
      throw new Error(`no text under the scope holds ${JSON.stringify(wanted)}`);
    }
    const range = document.createRange();
    range.setStart(first.node, index - first.start);
    range.setEnd(last.node, end - last.start);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, words);
}

export function rewriteText(body: string, options: readonly AskOption[], multiple = false): string {
  return JSON.stringify({
    body,
    multiple,
    options: options.map((option) => ({
      description: option.description ?? "",
      label: option.label,
    })),
  });
}

export async function askNow(askId: string) {
  return (await getAsk(askId)).ask;
}

export async function keptRewrite(
  askId: string,
  change: (question: string) => string = (question) => question.replace(QUESTION, REWRITTEN),
  describe: (option: AskOption) => string | undefined = () => undefined
): Promise<string> {
  const ask = await askNow(askId);
  const options = (ask.options ?? []).map((option) => ({
    ...option,
    description: describe(option) ?? option.description,
  }));
  return rewriteText(change(await recordedQuestion(ask)), options, ask.multiple);
}

async function recordedQuestion(
  ask: Pick<Ask, "block_artifact" | "block_id" | "question">
): Promise<string> {
  if (ask.block_id === null || ask.block_artifact === undefined) return ask.question;
  const lines = (await getArtifactText(ask.block_artifact.id)).markdown.split("\n");
  const opener = lines.findIndex((line) => line.startsWith(`:::ask{#${ask.block_id}`));
  if (opener < 0) throw new Error(`the document holds no decision block ${ask.block_id}`);
  const end = lines.findIndex(
    (line, index) => index > opener && (line.startsWith("- ") || line.startsWith(":::"))
  );
  return lines
    .slice(opener + 1, end)
    .join("\n")
    .trim();
}

export function rewriteRule(
  text: string,
  {
    chunkMs,
    contains = REWRITE_PROMPT,
    delayMs,
    held,
  }: { chunkMs?: number; contains?: string; delayMs?: number; held?: boolean } = {}
): FakeModelRule {
  return { contains, model: REWRITE_DEFINE_MODEL, reply: { chunkMs, delayMs, held, text } };
}

export async function rewriteCalls() {
  return (await modelRequests()).filter((request) => request.text.includes(REWRITE_PROMPT));
}

export function instructed(instructions: string): string {
  return `<reader_instructions>\n${instructions}\n</reader_instructions>`;
}

export function withKept(answer: string, kept: readonly string[] = []): string {
  return JSON.stringify({ ...(JSON.parse(answer) as object), kept });
}

export function defineRule(
  words: string,
  meaning: string,
  links: readonly string[]
): FakeModelRule {
  return {
    contains: DEFINE_PROMPT,
    model: REWRITE_DEFINE_MODEL,
    reply: { text: JSON.stringify({ definitions: [{ links, meaning, words }] }) },
  };
}

export async function definingBlockLink(seeded: Seeded): Promise<{ block: string; link: string }> {
  const block = await blockId(seeded.artifactId, DEFINING_PARAGRAPH);
  return { block, link: `dispatch://${seeded.issueKey}/spec#b-${block}` };
}

export async function callsOf(prompt: string): Promise<number> {
  return (await modelRequests()).filter(
    (request) => request.model === REWRITE_DEFINE_MODEL && request.text.includes(prompt)
  ).length;
}

export interface SentFrame {
  readonly id: string;
  readonly body: string;
  readonly actor: Actor;
  readonly mode: string;
}

export async function framesTo(session: string): Promise<SentFrame[]> {
  const frames: SentFrame[] = [];
  for (const send of await getSentMessages()) {
    if (send.target_session !== session || typeof send.payload !== "string") continue;
    try {
      const parsed = JSON.parse(send.payload) as {
        delivery?: { mode?: string };
        event?: { actor?: Actor; payload?: { body?: string; id?: string } };
      };
      frames.push({
        actor: parsed.event?.actor ?? { id: "", kind: "user" },
        body: parsed.event?.payload?.body ?? "",
        id: parsed.event?.payload?.id ?? "",
        mode: parsed.delivery?.mode ?? "",
      });
    } catch {}
  }
  return frames;
}

export interface RewriteEdit {
  readonly actor: Actor;
  readonly notify: boolean;
  readonly payload: {
    readonly id: string;
    readonly quiet?: boolean;
    readonly previous?: { readonly question?: string };
    readonly rewrite?: {
      readonly by: string;
      readonly asked_by: Actor;
      readonly agent_answer: boolean;
      readonly reason?: string;
      readonly original?: { readonly body?: string };
    };
  };
  readonly type: string;
}

function isRewriteEdit(value: unknown): value is RewriteEdit {
  if (typeof value !== "object" || value === null) return false;
  if (!("type" in value) || value.type !== "ask.edited") return false;
  if (!("payload" in value) || typeof value.payload !== "object" || value.payload === null) {
    return false;
  }
  return "id" in value.payload && typeof value.payload.id === "string";
}

export function rewriteEditOf(events: readonly unknown[], askId: string): RewriteEdit | undefined {
  return events
    .filter(isRewriteEdit)
    .filter((event) => event.payload.id === askId)
    .at(-1);
}

export function editsOf(events: readonly unknown[], askId: string): RewriteEdit[] {
  return events.filter(isRewriteEdit).filter((event) => event.payload.id === askId);
}

export type MenuItemId =
  | "ask-back"
  | "decline"
  | "define"
  | "hand-on"
  | "rewrite"
  | "rewrite-with-instructions";

export async function pressMenuItem(card: Locator, item: MenuItemId): Promise<void> {
  await card.locator("[data-ask-menu-button]").click();
  await card.page().locator(`[data-ask-menu] [data-ask-menu-item="${item}"]`).click();
}

export async function sendAskBack(card: Locator): Promise<void> {
  const action = card.locator("[data-ask-action]");
  if ((await action.textContent())?.trim() === "Ask back") await action.click();
  else await pressMenuItem(card, "ask-back");
}

export async function askBack(card: Locator, text: string): Promise<void> {
  await card.locator("[data-ask-answer]").fill(text);
  await sendAskBack(card);
}

export async function openAskRecipients(card: Locator): Promise<Locator> {
  await card.locator('[data-control="panel-trigger"]').click();
  return card.page().getByRole("dialog").getByRole("region", { name: "Recipients" });
}

export async function openCardRecipients(card: Locator): Promise<Locator> {
  const reaches = card.locator("[data-ask-reaches]");
  await reaches.click();
  await expect(reaches).toHaveAttribute("aria-expanded", "true");
  return card.getByRole("region", { name: "Recipients" });
}

export async function shownCardRecipients(card: Locator): Promise<Locator> {
  const reaches = card.locator("[data-ask-reaches]");
  if ((await reaches.getAttribute("aria-expanded")) === "true") {
    return card.getByRole("region", { name: "Recipients" });
  }
  return openCardRecipients(card);
}
