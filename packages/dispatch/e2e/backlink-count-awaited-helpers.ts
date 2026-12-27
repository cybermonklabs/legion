import type { Response } from "@playwright/test";

import type { LiveServerFrame } from "../web/src/api/types";
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { statusText } from "../web/src/features/project/board-model";
import {
  createComment,
  createIssue,
  getIssue,
  type IssueUpload,
  listIssues,
  patchIssue,
  removeTestArtifact,
} from "./api";
import type { IssuePageKind } from "./awaited-saves";
import type { PageClock } from "./backlink-count-awaited-clock";
import { AWAITED_ON_MAIN, PRIMARY_ISSUE } from "./backlink-count-pages-helpers";
import {
  CORPUS_ARM_NAMES,
  CORPUS_PROJECTS,
  type CorpusArmDelta,
  type CorpusFixture,
  type CorpusIssueArms,
  expect,
  type Locator,
  type Page,
  readCorpusArms,
} from "./corpus-test";
import {
  byCss,
  byRole,
  byTestId,
  cssString,
  type DrawnTarget,
  type DrawnWhen,
  toBeVisible,
  toHaveCount,
} from "./drawn-watch";
import { gotoIssue } from "./issue-page";
import { expectOpeningLanded, SELECTORS as NODE_SELECTORS } from "./issue-page-g";
import { childRow } from "./issue-page-i";
import { focusedRowFacts } from "./issue-page-m";
import { expectHeaderDrawn, issueHeader } from "./issue-page-p";
import { SELECTORS as THREAD_SELECTORS, THREADS } from "./issue-page-threads";
import type { LiveSockets } from "./live-socket-watch";
import { expandedState, settledState, settledValue } from "./settled";
import type { ApiRequests } from "./traffic";

const AWAITED_PROJECT = CORPUS_PROJECTS[0];
/** How every saved item names the large issue. */
export const CITATION = `dispatch://${PRIMARY_ISSUE}`;
const SHAPE_TAG = "run-01";
const SHAPE_KEY = "CORE-1";

/** `shape`, a corpus document an awaited save writes, read through the one fixture table, rewritten
 *  into this run as `bare-references.e2e.ts` rewrites its table into its world: the run's `tag` in
 *  place of `SHAPE_TAG` and `key` in place of `SHAPE_KEY`. Fails where the document holds no
 *  `SHAPE_TAG`, since nothing of it would then be this run's. */
export function inRun(shape: string, tag: string, key = SHAPE_KEY): string {
  if (!shape.includes(SHAPE_TAG)) {
    throw new Error(`setup: an awaited save's corpus document holds no ${SHAPE_TAG}: ${shape}`);
  }
  return shape.replaceAll(SHAPE_TAG, tag).replaceAll(SHAPE_KEY, key);
}

/** The agent that asks the questions and requests the approvals a person answers here: a person
 *  answers an agent's question, and an approval request waits on the issue's assignee. */
export const ASKER = {
  actor: { id: "awaited-save-asker", kind: "session" as const },
  as: "agent" as const,
};

/** What a step moves on the large issue's arms (`CorpusIssueArms`): `arms` exactly, and with
 *  `alone` nothing else. Without `alone` the step also moves rows that Dispatch derives from it
 *  and no act can name ahead: the comments a status change leaves, a closed issue's withdrawn
 *  question, the blocks and tuples a document's settlement writes. */
export interface ArmMoves {
  readonly alone: boolean;
  readonly arms: CorpusArmDelta;
}

export const NOTHING: ArmMoves = { alone: true, arms: {} };
export const COMMENT_CITATION: ArmMoves = {
  alone: true,
  arms: { comment_block_links: 1, mentions: 1 },
};

/** One run of one case. */
export interface AwaitedRun {
  readonly page: Page;
  readonly pageKind: IssuePageKind;
  readonly phone: boolean;
  readonly tag: string;
  readonly liveSockets: LiveSockets;
  readonly traffic: Pick<ApiRequests, "quietFor">;
}

/** A run set up to the act's last input. */
export interface PreparedAct {
  readonly target?: string;
  readonly setup: ArmMoves;
  readonly ready?: () => Promise<void>;
  readonly save: () => Promise<void>;
  readonly drawn: () => Promise<void>;
  readonly drawnWhen: DrawnWhen;
  readonly pageClock?: PageClock;
  readonly moves: ArmMoves;
  readonly changedBySave?: () => Promise<void>;
  readonly after?: () => Promise<void>;
  readonly afterMoves?: ArmMoves;
}

export interface AwaitedAct {
  readonly beforeRuns?: () => Promise<() => Promise<void>>;
  readonly prepare: (run: AwaitedRun) => Promise<PreparedAct>;
}

type IssueInput = Parameters<typeof createIssue>[0];

/** An issue of the run's own, which `force` takes past Dispatch's guard against a likely
 *  duplicate: each run's title differs from the run before it by the run's number alone. */
export function awaitedIssue(
  tag: string,
  fields: Omit<IssueInput, "force" | "project" | "title"> = {}
) {
  return createIssue({
    ...fields,
    force: true,
    project: AWAITED_PROJECT,
    title: `Awaited save ${tag}`,
  });
}

/** The id of `issue`'s primary document, which every issue the API makes holds. */
export function primaryDocument(issue: {
  readonly key: string;
  readonly primary_artifact_id?: string | null;
}): string {
  const id = issue.primary_artifact_id;
  if (!id) throw new Error(`${issue.key} holds no primary document`);
  return id;
}

/** A small corpus issue: the first child of the large issue by its number, which the corpus seeds
 *  with no document beyond its spec, no child and no other issue citing it. */
export async function smallCorpusIssue(): Promise<string> {
  const children = (await listIssues(AWAITED_PROJECT))
    .filter((issue) => issue.parent === PRIMARY_ISSUE)
    .map((issue) => issue.key)
    .sort((a, b) => Number(a.split("-")[1]) - Number(b.split("-")[1]));
  const first = children[0];
  if (first === undefined) throw new Error(`${PRIMARY_ISSUE} holds no child in the corpus`);
  return first;
}

/** Loads `key` on the page `pageKind` names, with the new page already turned on for the
 *  context: today's page at its tab `todayTab` once its title is drawn, and the new page's
 *  outline once its read of the issue has answered (`gotoIssue`). */
export async function loadIssue(
  page: Page,
  pageKind: IssuePageKind,
  key: string,
  todayTab = "conversation"
): Promise<void> {
  if (pageKind === "new") {
    await gotoIssue(page, `/issues/${key}/conversation`);
    return;
  }
  await page.goto(`/issues/${key}/${todayTab}`);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
}

/** The facts of the row `id` on the new page that `loadIssue` just loaded. The page puts its opening
 *  focus on a row once its reads settle, so a step that clears the focus before then sees it come
 *  back. Prints how long after the load's start that focus landed. */
export async function loadedRowFacts(page: Page, id: string): Promise<Locator> {
  await expectOpeningLanded(page);
  const landedMs = await page.evaluate(() => {
    const log: { t: number; type: string }[] = Reflect.get(window, "__focusLog") ?? [];
    return log.find(({ type }) => type === "focusin")?.t ?? null;
  });
  console.log(
    JSON.stringify({
      check: "c-page:opening-focus",
      landed_ms: landedMs,
      page: new URL(page.url()).pathname,
      server: AWAITED_ON_MAIN ? "main" : "head",
    })
  );
  return focusedRowFacts(page, id);
}

/** One turn of today's Conversation that holds `words`: the turn draws a citation as the issue's
 *  name, so a turn is found by words of its own text before the citation. */
export function conversationTurn(page: Page, words: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ hasText: words });
}

/** The new page's root (`issue-page-g.ts`'s `issuePage`). */
export const NEW_PAGE = byCss(NODE_SELECTORS.issuePage);
/** Its header (`issue-page-p.ts`'s `issueHeader`). */
export const NEW_HEADER = byCss("header[data-issue-header]", { within: NEW_PAGE });
const OUTLINE = byRole("tree", { has: CONTROL_LABELS.tree }, { within: NEW_PAGE });
/** The record opened in its Threads view (`issue-page-threads.ts`'s `openedRecord`). */
export const OPENED_RECORD = byCss(THREAD_SELECTORS.record, {
  within: byRole("region", { exact: THREADS }, { within: NEW_PAGE }),
});

/** A row of the outline, by its node's id (`issue-page-g.ts`'s `nodeRow`). */
export function nodeRowTarget(id: string): DrawnTarget {
  return byCss(`${NODE_SELECTORS.nodeRow}[data-node-id=${cssString(id)}]`, { within: NEW_PAGE });
}

/** A row of Details, by its label's words (`issue-page-h.ts`'s `detailsRow`). */
export function detailsRowTarget(label: string): DrawnTarget {
  return byCss("[data-margin-section] > div > div", {
    holding: byCss("*", { text: { exact: label } }),
    within: byTestId("issue-margin"),
  });
}

async function shutReviewPanel(page: Page): Promise<void> {
  const toggle = page.getByRole("button", { name: /review panel/i });
  if ((await expandedState("the review panel", toggle)) === "open") await toggle.click();
}

/** Clears today's margin off the Artifacts tab's controls: at 390 px its review panel
 *  (`shutReviewPanel`), and at 1440 px the comment margin, which the large issue's open question
 *  fills and which lies over the tab's Upload (`artifacts.e2e.ts`'s Hide margin and its rail). */
export async function clearMargin(page: Page, phone: boolean): Promise<void> {
  if (phone) {
    await shutReviewPanel(page);
    return;
  }
  const hide = page.getByRole("button", { name: "Hide margin" });
  const rail = page.getByTestId("margin-rail");
  const state = await settledState("today's comment margin", [
    ["shown", hide],
    ["hidden", rail],
  ]);
  if (state === "shown") await hide.click();
  await expect(rail).toBeVisible();
}

/** The large issue's arms, read until two reads agree, so a write still landing is not read
 *  half done. */
export function largeIssueArms(): Promise<CorpusIssueArms> {
  return settledValue(`${PRIMARY_ISSUE}'s arms`, async () => {
    const arms = (await readCorpusArms([PRIMARY_ISSUE]))[PRIMARY_ISSUE];
    if (arms === undefined) throw new Error(`the corpus holds no ${PRIMARY_ISSUE}`);
    return arms;
  });
}

/** Fails unless `step` moved the large issue's arms, since `before`, as `moves` says, then
 *  records what it moved, so each later run's `corpus.verify()` holds the corpus to it; answers
 *  the arms read. A step with `alone` names everything it moves, so what it records is what it
 *  names. */
export async function recordMoves(
  corpus: CorpusFixture,
  step: string,
  before: CorpusIssueArms,
  moves: ArmMoves
): Promise<CorpusIssueArms> {
  const after = await largeIssueArms();
  const moved: CorpusArmDelta = {};
  const named: CorpusArmDelta = {};
  const expected: CorpusArmDelta = {};
  for (const arm of CORPUS_ARM_NAMES) {
    moved[arm] = after[arm] - before[arm];
    if (moves.alone || moves.arms[arm] !== undefined) {
      named[arm] = moved[arm];
      expected[arm] = moves.arms[arm] ?? 0;
    }
  }
  expect(named, `${step} moved ${PRIMARY_ISSUE}'s arms otherwise than it names`).toEqual(expected);
  corpus.recordDelta(PRIMARY_ISSUE, moved);
  return after;
}

/** Watches, from before the save, for the page's own upload to `issue`
 *  (`POST /api/v1/issues/{key}/artifacts`), so the run reads the artifact its own upload stored
 *  from that upload's answer and never looks one up by name or in a list. Answers the read of
 *  that artifact, which ends the watch and fails unless the run sent exactly one such upload and
 *  the server stored it. */
export function watchUpload(page: Page, issue: string): () => Promise<IssueUpload["artifact"]> {
  const path = `/api/v1/issues/${issue}/artifacts`;
  const answers: Response[] = [];
  const answered = (response: Response) => {
    if (response.request().method() === "POST" && new URL(response.url()).pathname === path) {
      answers.push(response);
    }
  };
  page.on("response", answered);
  return async () => {
    page.off("response", answered);
    const [answer, ...more] = answers;
    if (answer === undefined || more.length > 0) {
      throw new Error(`the run sent ${answers.length} uploads to ${issue}, want its act's one`);
    }
    expect(answer.status(), `the run's upload to ${issue}`).toBe(201);
    return ((await answer.json()) as IssueUpload).artifact;
  };
}

const REMOVAL_QUIET_MS = 500;

/** Fails unless the page has had nothing in flight for `quietMs` within 30 s, with `message` as
 *  the failure's words: the spacing between one timed run and the next, which no run's verdict
 *  reads, so a fixed quiet window paces it the same way on both servers. */
export async function expectQuietFor(
  traffic: AwaitedRun["traffic"],
  quietMs: number,
  message: string
): Promise<void> {
  await expect
    .poll(() => traffic.quietFor(quietMs), {
      message,
      intervals: [100],
      timeout: 30_000,
    })
    .toBe(true);
}

function removalFrame(liveSockets: LiveSockets, id: string): Promise<unknown> {
  const sockets = [...liveSockets.open];
  if (sockets.length === 0) {
    throw new Error(`the page holds no open live socket to take the removal of ${id} from`);
  }
  return Promise.any(
    sockets.map((socket) =>
      socket.waitForEvent("framereceived", {
        predicate: ({ payload }) => {
          const frame = JSON.parse(String(payload)) as LiveServerFrame;
          return (
            frame.type === "event" &&
            frame.event.type === "artifact.removed" &&
            frame.event.payload.artifact.id === id
          );
        },
        timeout: 30_000,
      })
    )
  );
}

/**
 * Removes `artifact`, which the run's own upload stored (`watchUpload`), once the act is read,
 * through the test hook (`removeTestArtifact`): `DELETE` marks a document deleted and keeps its
 * rows, and refuses a file or a picture, and each run must find the page as the first run found
 * it, or the act's time grows with run order on both servers. Then waits until the page has taken
 * the removal in - its live socket's `artifact.removed` frame, and `gone` drawn gone where the
 * page draws the artifact - and
 * has had nothing in flight for `REMOVAL_QUIET_MS`, so the reads that frame sends land before the
 * next run's timed window.
 */
export async function removeUpload(
  { liveSockets, traffic }: AwaitedRun,
  artifact: IssueUpload["artifact"],
  gone?: Locator
): Promise<void> {
  await Promise.all([removalFrame(liveSockets, artifact.id), removeTestArtifact(artifact.id)]);
  if (gone !== undefined) await expect(gone).toHaveCount(0);
  await expectQuietFor(
    traffic,
    REMOVAL_QUIET_MS,
    `the page never went quiet after it took in the removal of ${artifact.slug}`
  );
}

/** Makes an issue of the run's own whose spec holds words a suggestion replaces with words that
 *  cite the large issue (`threads.e2e.ts`'s anchored suggestions), and sets the run to decide it
 *  with the control `names` gives for the page (`suggestionDecision`). */
export async function decideSuggestion(
  page: Page,
  pageKind: IssuePageKind,
  tag: string,
  names: { readonly new: string; readonly today: string }
): Promise<PreparedAct> {
  const host = await awaitedIssue(tag, {
    spec: `Awaited save ${tag}: these words are replaced.\n`,
  });
  const suggestion = await createComment(host.key, {
    anchor: { artifact: "spec", quote: "these words are replaced" },
    body: `Awaited save ${tag} suggests a citation.`,
    suggestion: { replace_with: `these words cite ${CITATION}` },
  });
  return suggestionDecision(page, pageKind, host.key, suggestion.id, names);
}

/** Loads the Conversation of `key`, which holds the suggestion `suggestionId`, and sets the run to
 *  decide it with the control `names` gives for the page: on today's page the suggestion's
 *  Conversation card's, on the new page Details' facts of its row. The saved result is the
 *  suggestion drawn decided, with neither decision offered any more. */
export async function suggestionDecision(
  page: Page,
  pageKind: IssuePageKind,
  key: string,
  suggestionId: string,
  names: { readonly new: string; readonly today: string }
): Promise<PreparedAct> {
  await loadIssue(page, pageKind, key);
  const turnCss = `[data-turn=${cssString(`comment:${suggestionId}`)}]`;
  const control =
    pageKind === "today"
      ? page
          .locator(turnCss)
          .getByTestId(`margin-comment-${suggestionId}`)
          .getByRole("button", { name: names.today })
      : (await loadedRowFacts(page, suggestionId)).getByRole("button", {
          exact: true,
          name: names.new,
        });
  await expect(control).toBeVisible();
  const drawnWhen: DrawnWhen =
    pageKind === "today"
      ? {
          name: `${names.today} gone from the suggestion's card`,
          parts: [
            toHaveCount(
              byRole(
                "button",
                { has: names.today },
                {
                  within: byTestId(`margin-comment-${suggestionId}`, { within: byCss(turnCss) }),
                }
              ),
              0
            ),
          ],
        }
      : {
          name: `${names.new} gone from the focused row's facts in Details`,
          parts: [
            toHaveCount(
              byRole(
                "button",
                { exact: names.new },
                {
                  within: byTestId("focused-node-facts", {
                    within: byTestId("desktop-margin-shell"),
                  }),
                }
              ),
              0
            ),
          ],
        };
  return {
    drawn: () => expect(control).toHaveCount(0),
    drawnWhen,
    moves: { alone: false, arms: {} },
    save: () => control.click(),
    setup: NOTHING,
  };
}

/**
 * Closing a small corpus issue with Unlink them for the one open child a run gives it, which its
 * count's children arm holds: today's from its header's Close issue and the rule's question
 * (`parent-status-choice.e2e.ts`), the new page's from its header's actions menu
 * (`IssueHeader.tsx`'s Close issue) and the same question (`IssueStatusNotes.tsx`'s
 * `ParentStatusDialog`). Unlink them unlinks every open child, so any open child it holds is
 * closed once before the first run, and each run's close is undone after it; both are put back
 * after the last run. Not on the large issue: main's status move of it takes more than 200 ms at
 * the server by itself (`PreparedAct.target`). The large issue's arms move with neither step.
 */
export function statusMoveAct(): AwaitedAct {
  let parent = "";
  let status = "";
  const reopen = async () => {
    if ((await getIssue(parent)).status !== status) {
      await patchIssue(parent, { status });
    }
  };
  return {
    beforeRuns: async () => {
      parent = await smallCorpusIssue();
      status = (await getIssue(parent)).status;
      const open = (await listIssues(AWAITED_PROJECT)).filter(
        (issue) => issue.parent === parent && issue.status !== "done"
      );
      for (const child of open) await patchIssue(child.key, { status: "done" });
      return async () => {
        await reopen();
        for (const child of open) await patchIssue(child.key, { status: child.status });
      };
    },
    prepare: async ({ page, pageKind, tag }) => {
      const child = await createIssue({
        force: true,
        parent,
        project: AWAITED_PROJECT,
        title: `Awaited save ${tag}`,
      });
      const question = page.getByRole("dialog", {
        name: `Move ${parent} to ${statusText("done")}?`,
      });
      let childDrawn: Locator;
      let closed: Locator;
      let drawnWhen: DrawnWhen;
      if (pageKind === "today") {
        await loadIssue(page, "today", parent, "children");
        const header = page.getByTestId("issue-header");
        childDrawn = page
          .locator("#issue-children-panel")
          .getByRole("link", { name: `${child.key} · ${child.title}` });
        closed = header.getByRole("button", { exact: true, name: "Reopen issue" });
        await expect(childDrawn).toBeVisible();
        drawnWhen = {
          name: `Reopen issue shown in the header, and ${child.key}'s link gone from the Children tab`,
          parts: [
            toBeVisible(
              byRole("button", { exact: "Reopen issue" }, { within: byTestId("issue-header") })
            ),
            toHaveCount(
              byRole(
                "link",
                { has: `${child.key} · ${child.title}` },
                { within: byCss("#issue-children-panel") }
              ),
              0
            ),
          ],
        };
        await header.getByRole("button", { exact: true, name: "Close issue" }).click();
      } else {
        await loadIssue(page, "new", parent);
        await expectHeaderDrawn(page);
        childDrawn = childRow(page, child.key);
        closed = issueHeader(page).getByText(STATE_LINES.closed, { exact: true });
        await expect(childDrawn.first()).toBeVisible();
        drawnWhen = {
          name: `the header's line "${STATE_LINES.closed}" shown, and ${child.key}'s row gone from the outline`,
          parts: [
            toBeVisible(byCss("p", { text: { exact: STATE_LINES.closed }, within: NEW_HEADER })),
            toHaveCount(
              byCss(`${NODE_SELECTORS.nodeRow}[data-node-id=${cssString(child.key)}]`, {
                within: OUTLINE,
              }),
              0
            ),
          ],
        };
        const header = issueHeader(page);
        await header
          .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions })
          .click();
        await header.getByRole("button", { exact: true, name: CONTROL_LABELS.close_issue }).click();
      }
      const unlink = question.getByRole("button", { exact: true, name: "Unlink them" });
      await expect(unlink).toBeEnabled();
      return {
        after: reopen,
        drawn: async () => {
          await expect(closed).toBeVisible();
          await expect(childDrawn).toHaveCount(0);
        },
        drawnWhen,
        moves: NOTHING,
        save: () => unlink.click(),
        setup: NOTHING,
        target: parent,
      };
    },
  };
}
