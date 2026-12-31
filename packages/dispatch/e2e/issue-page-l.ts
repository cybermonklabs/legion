import { expect, type Locator, type Page, type Route } from "@playwright/test";

import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getArtifact,
  recordCheckResult,
} from "./api";
import { marginShell } from "./issue-page";
import { focusRow, READER, recorderActor, rowAct } from "./issue-page-g";
import { focusedNodeId, onScreen } from "./issue-page-i";
import { daemonOf } from "./issue-page-m";

export function composer(page: Page): Locator {
  return page.getByTestId("issue-composer");
}

export function composerForm(page: Page): Locator {
  return composer(page).locator("[data-issue-composer]:visible");
}

export function composerField(page: Page): Locator {
  return composer(page).locator("textarea:visible");
}

export function composerTarget(page: Page): Locator {
  return composer(page).locator("[data-composer-target]:visible");
}

export function composerKind(page: Page, kind: "ask" | "comment"): Locator {
  return composer(page).locator(`[data-composer-kind="${kind}"]`);
}

export function outlineEnd(page: Page): Locator {
  return page.locator("[data-outline-end]");
}

export async function sendFromComposer(page: Page, text: string): Promise<void> {
  const field = composerField(page).first();
  await field.fill(text);
  await field.press("Enter");
  await expect(field).toHaveValue("");
}

export async function expectSentLanded(page: Page, id: string): Promise<void> {
  await expect
    .poll(() => focusedNodeId(page), {
      message: `the page put no focus on ${id}, the row the reader just sent`,
    })
    .toBe(id);
}

export async function replyFromRow(page: Page, id: string, text: string): Promise<void> {
  const row = await focusRow(page, id);
  await rowAct(row, "reply").click();
  await expect(composerTarget(page), `Reply on ${id} draws no target line`).toBeVisible();
  await sendFromComposer(page, text);
}

export async function sendWithKeys(page: Page, id: string, words: string): Promise<void> {
  await focusRow(page, id);
  await page.keyboard.press("r");
  await expect(composerField(page), "r put no caret in the box").toBeFocused();
  await page.keyboard.type(words);
  await page.keyboard.press("Enter");
}

export async function holdPostAnswers(
  page: Page,
  pattern: string
): Promise<{ readonly release: () => Promise<void> }> {
  const { promise: held, resolve } = Promise.withResolvers<void>();
  const hold = async (route: Route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const answer = await route.fetch();
    await held;
    await route.fulfill({ response: answer });
  };
  await page.route(pattern, hold);
  return {
    release: async () => {
      resolve();
      await page.unroute(pattern, hold);
    },
  };
}

export async function clearOfBox(row: Locator): Promise<boolean> {
  if (!(await onScreen(row))) return false;
  return await row.first().evaluate((element) => {
    const box = document.querySelector<HTMLElement>('[data-testid="issue-composer"]');
    const top =
      box === null || box.closest("[hidden]") !== null
        ? window.innerHeight
        : box.getBoundingClientRect().top;
    return element.getBoundingClientRect().bottom <= top + 1;
  });
}

export function wordsInField(
  field: Locator,
  words: string
): Promise<{ readonly room: number; readonly width: number }> {
  return field.evaluate(async (element, text) => {
    const style = getComputedStyle(element);
    const font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
    await document.fonts.load(font, text).catch(() => []);
    await document.fonts.ready;
    const context = document.createElement("canvas").getContext("2d");
    if (context === null) throw new Error("the browser draws no 2d canvas to measure words in");
    context.font = font;
    return {
      room:
        element.clientWidth -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight),
      width: context.measureText(text).width,
    };
  }, words);
}

export function placesHolding(page: Page, words: string): Promise<(string | null)[]> {
  return page.evaluate((text) => {
    const places: (string | null)[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (!(node.textContent ?? "").includes(text)) continue;
      const place = node.parentElement?.closest("[data-node-row], [data-contents-entry]") ?? null;
      places.push(
        place?.getAttribute("data-contents-entry") ?? place?.getAttribute("data-node-id") ?? null
      );
    }
    for (const field of document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(
      "input, textarea"
    )) {
      if (field.value.includes(text)) places.push("field");
    }
    return places;
  }, words);
}

export function endPlace(
  page: Page,
  lastRow: string
): Promise<{
  readonly boxTop: number;
  readonly endTop: number;
  readonly lastBottom: number;
  readonly viewport: number;
} | null> {
  return page.evaluate((id) => {
    const end = document.querySelector("[data-outline-end]");
    const box = document.querySelector('[data-testid="issue-composer"]');
    const row = document.querySelector(`[data-issue-page] [data-node-row][data-node-id="${id}"]`);
    if (end === null || box === null || row === null) return null;
    return {
      boxTop: box.getBoundingClientRect().top,
      endTop: end.getBoundingClientRect().top,
      lastBottom: row.getBoundingClientRect().bottom,
      viewport: window.innerHeight,
    };
  }, lastRow);
}

export async function scrollEndUnderBox(page: Page, lastRow: string): Promise<void> {
  await page.evaluate((id) => {
    const last = document.querySelector(`[data-issue-page] [data-node-row][data-node-id="${id}"]`);
    const box = document.querySelector('[data-testid="issue-composer"]');
    if (last === null || box === null) throw new Error("the page draws no last row or no box");
    const boxTop = box.getBoundingClientRect().top;
    const height = window.innerHeight - boxTop;
    window.scrollBy({
      behavior: "instant",
      top: last.getBoundingClientRect().bottom - (boxTop + height / 2),
    });
  }, lastRow);
}

export function panelEntry(page: Page, words: string): Locator {
  return marginShell(page).locator("[data-history-item]").filter({ hasText: words });
}

const PROJECT = "BOX";

const WRITER = "bob";

const AGENT = {
  actor: { id: "e2e-box-asker", kind: "session" as const },
  as: "agent" as const,
};

async function writeComments(key: string, count: number, of: string): Promise<string[]> {
  const comments: string[] = [];
  for (let at = 1; at <= count; at += 1) {
    const comment = await createComment(
      key,
      { body: `Comment ${at} of ${of}, written by bob.` },
      { login: WRITER }
    );
    comments.push(comment.id);
  }
  return comments;
}

export interface FortyCommentsSeed {
  readonly comments: readonly string[];
  readonly key: string;
  readonly question: string;
}

export async function seedFortyComments(): Promise<FortyCommentsSeed> {
  await createProject({ key: PROJECT, name: "The box at the foot" });
  const issue = await createIssue(
    { force: true, project: PROJECT, title: "Forty comments run past the screen" },
    { login: WRITER }
  );
  const question = await createAsk(
    issue.key,
    {
      options: [{ label: "Left" }, { label: "Right" }],
      question: "Which side does the box keep its controls on?",
    },
    AGENT
  );
  const comments = await writeComments(issue.key, 40, "forty");
  return { comments, key: issue.key, question: question.id };
}

export async function seedUnreadIssue(title: string, spec?: string): Promise<string> {
  const issue = await createIssue(
    { force: true, project: PROJECT, title, ...(spec === undefined ? {} : { spec }) },
    { login: WRITER }
  );
  await createComment(
    issue.key,
    { body: "One comment the reader has not read." },
    { login: WRITER }
  );
  return issue.key;
}

export const STATEMENT_BLOCKS = {
  cites: "r-cites",
  twice: "r-twice",
  two: "r-two",
} as const;

export const STATEMENT_WORDS = {
  citesLead: "A comment on this statement goes in the margin beside it",
  first: "The first paragraph of this statement says what it holds.",
  second: "Its second paragraph says why it holds it.",
  twice: "The draft stays in the box until it is sent.",
} as const;

export const CITED_TITLE = "The issue a statement cites";

export function citesWords(cited: string): string {
  return `${STATEMENT_WORDS.citesLead}, as dispatch://${cited} asks.`;
}

export interface StatementsSeed {
  readonly cited: string;
  readonly key: string;
  readonly specArtifactId: string;
  readonly specSlug: string;
}

export async function seedStatements(): Promise<StatementsSeed> {
  await createProject({ key: PROJECT, name: "The box at the foot" });
  const cited = await createIssue({
    force: true,
    project: PROJECT,
    title: CITED_TITLE,
  });
  const spec = [
    `:::requirement{#${STATEMENT_BLOCKS.cites}}`,
    citesWords(cited.key),
    ":::",
    "",
    `:::requirement{#${STATEMENT_BLOCKS.two}}`,
    STATEMENT_WORDS.first,
    "",
    STATEMENT_WORDS.second,
    ":::",
    "",
    `:::requirement{#${STATEMENT_BLOCKS.twice}}`,
    STATEMENT_WORDS.twice,
    ":::",
    "",
    STATEMENT_WORDS.twice,
    "",
  ].join("\n");
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec,
    title: "A comment on a statement goes beside it",
  });
  const specArtifactId = issue.primary_artifact_id ?? "";
  return {
    cited: cited.key,
    key: issue.key,
    specArtifactId,
    specSlug: (await getArtifact(specArtifactId)).slug,
  };
}

const PAST_FIFTY = 55;

export interface PastFiftySeed {
  readonly comments: readonly string[];
  readonly key: string;
}

export async function seedPastFifty(): Promise<PastFiftySeed> {
  await createProject({ key: PROJECT, name: "The box at the foot" });
  const issue = await createIssue(
    { force: true, project: PROJECT, title: "More comments than the outline draws at once" },
    { login: WRITER }
  );
  const comments = await writeComments(issue.key, PAST_FIFTY, `${PAST_FIFTY}`);
  return { comments, key: issue.key };
}

export interface ResultAfterActSeed {
  readonly comment: string;
  readonly key: string;
}

export async function seedResultAfterAct(): Promise<ResultAfterActSeed> {
  await createProject({ key: PROJECT, name: "The box at the foot" });
  const issue = await createIssue(
    {
      force: true,
      project: PROJECT,
      spec: ":::requirement{#r-one}\nThe box stays at the foot of the screen.\n:::\n",
      title: "A result recorded after the newest act",
    },
    { login: WRITER }
  );
  await createIssueArtifact(issue.key, {
    content:
      `:::check{#c1 serves="dispatch://${issue.key}/spec#b-r-one" surface="browser" ` +
      `run="bun run e2e" when="before_merge"}\nThe box is at the foot.\n:::\n`,
    name: "verification.md",
  });
  const comment = await createComment(
    issue.key,
    { body: "The newest act on the issue, written before the check's result." },
    { login: WRITER }
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c1",
      commit: "a".repeat(40),
      negative_control: "Took the box off the foot and the run failed.",
      observed: "The box is at the foot.",
      role: "tester",
      verdict: "pass",
    },
    { actor: recorderActor, as: "agent" }
  );
  return { comment: comment.id, key: issue.key };
}

export interface SeededEntry {
  readonly id: string;
  readonly words: string;
}

export interface HistoryTurnsSeed {
  readonly agent: SeededEntry;
  readonly daemon: SeededEntry;
  readonly key: string;
  readonly own: SeededEntry;
}

export async function seedHistoryTurns(): Promise<HistoryTurnsSeed> {
  await createProject({ key: PROJECT, name: "The box at the foot" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "The panel's history holds turns a reply can answer",
  });
  const daemonWords = "The planner's session was replaced; its claim moves to the new one.";
  const daemon = await createMessage(issue.key, { body: daemonWords }, daemonOf(PROJECT));
  const agentWords = "Status: the plan is drafted and waits on its review.";
  const agent = await createComment(issue.key, { body: agentWords }, AGENT);
  const ownWords = "A comment of the reader's own, which its writer alone edits.";
  const own = await createComment(issue.key, { body: ownWords }, { login: READER });
  return {
    agent: { id: agent.id, words: agentWords },
    daemon: { id: daemon.id, words: daemonWords },
    key: issue.key,
    own: { id: own.id, words: ownWords },
  };
}
