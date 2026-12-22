// Shared types, corpus arm helpers, setup/cleanup helpers, and reusable act builders for the
// awaited-save checks (`e2e/backlink-count-awaited.e2e.ts` and
// `e2e/backlink-count-awaited-acts.ts`).
//
// Every act targets the large issue `PRIMARY_ISSUE`: what a run saves cites it, or changes one of
// its counted relations (its children, the issues that wait on it, its documents). A run makes
// what its act needs afresh, through `e2e/api.ts` or through the page where the API has no such
// write, loads the page, and waits for it to draw what the act starts from; only the act's last
// input - the click, key or paste that saves - to the drawn saved result is timed, by the page's
// own clock for every act on both pages: a watch in the page stamps the input event and the frame
// that draws the result (`drawn-watch.ts`, `PreparedAct.drawnWhen`). An act whose result needs
// reads the page does not hold is held to three limits read in that clock too (`PageClock`). The
// issues a run makes for itself are in the corpus's first project, whose next key is past the
// seed's.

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
import { PRIMARY_ISSUE } from "./backlink-count-pages-helpers";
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
import { SELECTORS as NODE_SELECTORS } from "./issue-page-g";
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
/** What the corpus documents an awaited save writes (`pmdoc/testdata/corpus/awaited-save-*.md`)
 *  are written for: the run `run-01` on the issue `CORE-1`, which `inRun` replaces. */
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
  /** The `iphone` project's 390 px, where a few controls are behind a panel the act opens first. */
  readonly phone: boolean;
  /** Names what this run writes, so no earlier run's item is found in its place. */
  readonly tag: string;
  /** The page's live sockets since the case began (`watchLiveSockets`). */
  readonly liveSockets: LiveSockets;
  /** What the page has had in flight since the case began (`watchApiRequests`). */
  readonly traffic: Pick<ApiRequests, "quietFor">;
}

/** A run set up to the act's last input. */
export interface PreparedAct {
  /** The corpus issue whose count the act changes, which the run reads Q(NULL) of before and
   *  after the act: the large issue where none is named. The plan has each act run on a corpus
   *  issue whose count it changes; an act written on the issue's own page takes a small one, since
   *  main's save of such an act on the large issue takes more than 200 ms at the server by itself
   *  (a status move that unlinks a child of SHAPEA-1, 65 children: p50 214 ms on the base). */
  readonly target?: string;
  /** What making the run's own items moved on the large issue. */
  readonly setup: ArmMoves;
  /** Untimed steps taken after the large issue's count is read and after every untimed wait of
   *  the run, as the act's last steps before the measurement's setup and its input, for an act
   *  whose setup would reach the count by itself if it were taken earlier. */
  readonly ready?: () => Promise<void>;
  /** The act's last input. */
  readonly save: () => Promise<void>;
  /** The act's own locator expects of the saved result the row names, run once the watch of
   *  `drawnWhen` has seen it drawn, so they resolve at once and time nothing. */
  readonly drawn: () => Promise<void>;
  /** The saved result the row names, as the condition the page's own watch evaluates
   *  (`drawn-watch.ts`): the condition `drawn` expects, every part of it. The act's time runs
   *  from its input event to the frame that draws the result, both on the page's clock. */
  readonly drawnWhen: DrawnWhen;
  /** Where the act's result needs reads the page does not hold, the page's recorder of the three
   *  limits it is held to (`READ_LIMITS`), on the same clock as the watch. */
  readonly pageClock?: PageClock;
  /** What the act moves on the large issue. */
  readonly moves: ArmMoves;
  /** Fails where what changed the count the run reads after the act was written before the act's
   *  input, by a step of `ready` the server settled by itself: run once that change has landed. */
  readonly changedBySave?: () => Promise<void>;
  /** Puts back what the next run must find as the case began, once the act is read. */
  readonly after?: () => Promise<void>;
  /** What `after` moves on the large issue, where it moves anything: held to it, and recorded,
   *  from the arms the act's own record read. */
  readonly afterMoves?: ArmMoves;
}

export interface AwaitedAct {
  /** Runs once before the case's first run, and answers what puts back what it changed. */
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

/** One turn of today's Conversation that holds `words`: the turn draws a citation as the issue's
 *  name, so a turn is found by words of its own text before the citation. */
export function conversationTurn(page: Page, words: string): Locator {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ hasText: words });
}

// The new page's parts as the drawn watch reads them, each as the e2e helper named beside it
// reads it with a locator.

/** The new page's root (`issue-page-g.ts`'s `issuePage`). */
export const NEW_PAGE = byCss(NODE_SELECTORS.issuePage);
/** Its header (`issue-page-p.ts`'s `issueHeader`). */
export const NEW_HEADER = byCss("header[data-issue-header]", { within: NEW_PAGE });
/** Its outline (`issue-page-g.ts`'s `tree`). */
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

/** Shuts today's review panel where it is open over the page at 390 px, as
 *  `artifacts.e2e.ts` does before it reaches the Artifacts tab's controls. */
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
  // The margin stays hidden for the context once a run hid it.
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

/** How long the page must have had nothing in flight once it has taken a removal in, before the
 *  run goes on (`removeUpload`). */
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
      // The predicate reads only local state, so the default backoff would only add time.
      intervals: [100],
      timeout: 30_000,
    })
    .toBe(true);
}

/** Resolves once one of the page's open live sockets receives the `artifact.removed` event of the
 *  artifact `id` (`LiveEventFrame`), which is the page taking the removal in. Called before the
 *  removal, so the frame cannot come first. */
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
      : (await focusedRowFacts(page, suggestionId)).getByRole("button", {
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
          // `issue-page-m.ts`'s `focusedRowFacts` reads the facts in `issue-page.ts`'s
          // `marginShell`.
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
            // `getByText`'s exact text, which `IssueHeader.tsx` draws as a `p`.
            toBeVisible(byCss("p", { text: { exact: STATE_LINES.closed }, within: NEW_HEADER })),
            toHaveCount(
              byCss(`${NODE_SELECTORS.nodeRow}[data-node-id=${cssString(child.key)}]`, {
                within: OUTLINE,
              }),
              0
            ),
          ],
        };
        // The new page's Status offers no Done: its header's actions menu closes an issue
        // (`IssueHeader.tsx`'s close action, `issue-page-p.e2e.ts`'s actions menu).
        const header = issueHeader(page);
        await header
          .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions })
          .click();
        await header.getByRole("button", { exact: true, name: CONTROL_LABELS.close_issue }).click();
      }
      // Each choice waits for its own dry run, so the timed press is not the wait for it.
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
