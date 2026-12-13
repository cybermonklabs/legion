import type { Page, Request, Response } from "@playwright/test";

import { attributeActGets, installScheduledReadTracker } from "./act-read-attribution";
import {
  type ActArm,
  type ActPaint,
  type ActSnapshot,
  armAct,
  installActTiming,
  judgeActTiming,
  readAct,
  waitForActPainted,
} from "./act-timing";
import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createComment,
  createIssue,
  getIssue,
  listIssueMessages,
  listMyReplies,
  markThreadRead,
  putIssueState,
} from "./api";
import { mainHolds, seedDashboard, seedMetStatements } from "./dashboard-seed";
import { itemsOf, nextFive, TILES, waitingOf } from "./dashboard-support";
import {
  FIRST_LOAD_WORDS,
  type FirstLoadSeed,
  namesPath,
  pressView,
  seedFirstLoad,
  seedRefusedCheck,
  treeNamesPath,
  viewControl,
  viewPath,
} from "./first-load-fixture";
import { nextFrames } from "./frames";
import { asPlanner } from "./issue-layout-seed-support";
import { gotoIssue, marginShell } from "./issue-page";
import { blockNode, nodeRow, rowAct } from "./issue-page-g";
import { statementBlock } from "./issue-page-j";
import { composerField, composerTarget } from "./issue-page-l";
import { historyItem, historyPanel } from "./issue-page-m";
import {
  LIVE_PLANNER,
  NEW_THREAD,
  newThreadPanel,
  openedRecord,
  recordEntry,
  seedParties,
  seedThreads,
  threadRow,
  threadsList,
} from "./issue-page-threads";
import { refPicker } from "./ref-picker";
import { expandedState, settledState } from "./settled";
import { expect, type TestInfo } from "./test";
import { expectLoadSettled, LOAD_QUIET_MS, watchApiRequests } from "./traffic";

export interface PreparedAct {
  readonly input: string;
  readonly scope: string;
  readonly reads: readonly string[];
  readonly chainedReads?: ActArm["chainedReads"];
  readonly paints: readonly ActPaint[];
  press(): Promise<void>;
  drawn(): Promise<void>;
  readonly omittedAgent?: string;
  after?(): Promise<void>;
}
interface ActStart {
  readonly key: string;
  readonly path: string;
  ready(): Promise<PreparedAct>;
}

export interface FirstLoadAct {
  readonly id: string;
  readonly title: string;
  /** Only acts that neither seed extra records nor change issue content may share a seed. */
  readonly readOnly?: boolean;
  /** Records independent useCatchUp reads without changing the page's schedule. */
  readonly attributeScheduledReads?: boolean;
  /** Details opens one catch-up group; Reply must use a group established before the press. */
  readonly allowActOpenedCatchUpGroup?: boolean;
  /** An act with no moved read records timings without enforcing the R2 clock. */
  readonly unboundedTiming?: boolean;
  prepare(page: Page, sharedSeed?: FirstLoadSeed): Promise<ActStart>;
}

/** How long past its due time a catch-up timer of the history may take to run. */
const CATCH_UP_TIMER_MARGIN_MS = 5_000;

/** Calls to p declare Element Timing, never a fallback chosen from missing entries. */
const p = (selector: string, text: string, reads: readonly string[]): ActPaint => ({
  mode: "element",
  selector,
  text,
  reads,
});
const framePaint = (selector: string, text: string, reads: readonly string[]): ActPaint => ({
  mode: "frame",
  selector,
  text,
  reads,
});
const heldPaint = (selector: string, text: string): ActPaint => ({
  mode: "held",
  selector,
  text,
  reads: [],
});
const issueReads = (key: string, paths: readonly string[]) =>
  paths.map((path) => `/api/v1/issues/${key}/${path}`);
const detailControl = '[data-testid="issue-details-control"]';

function detailsAct(view: "spec" | "plan"): FirstLoadAct {
  return {
    id: `details-${view}`,
    title: `Details from ${view === "spec" ? "Spec" : "Plan"} reads history once, keeps Files' version count, and reads no earlier result body`,
    attributeScheduledReads: true,
    allowActOpenedCatchUpGroup: true,
    async prepare(page) {
      const seed = await seedFirstLoad();
      const browser = page.context().browser();
      if (browser === null) throw new Error("The refused-check fixture requires a browser");
      const refusedCheck = await seedRefusedCheck(browser, seed);
      const issue = await getIssue(seed.key);
      const versions = issue.artifacts?.find((artifact) => artifact.id === seed.specArtifactId)
        ?.versions?.length;
      expect(versions).toBeGreaterThan(1);
      return {
        key: seed.key,
        path: viewPath(seed.key, view),
        async ready() {
          await expect(page.locator("[data-plan-body], [data-spec-body]").first()).toBeVisible();
          await expect(marginShell(page)).toBeHidden();
          const repo = issue.repo;
          if (repo === undefined || repo === null)
            throw new Error("The first-load fixture did not retain its seeded repository");
          const pull = `/api/github/rest/repos/${repo}/pulls/11`;
          const prReads = [
            pull,
            `/api/github/rest/repos/${repo}/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/check-runs?per_page=100&page=1`,
            `/api/github/rest/repos/${repo}/actions/runs?head_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&per_page=100&page=1`,
          ];
          const events = issueReads(seed.key, [
            "events?exclude_types=comment.answered%2Ccomment.created%2Ccomment.deleted%2Ccomment.edited%2Cmessage.accepted%2Cmessage.answered%2Cmessage.created%2Cmessage.deleted%2Cmessage.edited&limit=200&order=desc",
          ]);
          const reads = [
            ...issueReads(seed.key, [
              "comments",
              "messages",
              ...(view === "plan" ? ["asks?state=all"] : []),
              "handoffs",
              "steps",
              `results?check=${refusedCheck}&results=none`,
            ]),
            ...events,
            ...prReads,
            "/api/v1/agents/states?id=issue-layout-planner&id=legion-daemon%3ALAY",
            `/api/v1/references?kind=blocked_by&to=dispatch%3A%2F%2F${seed.key}`,
          ];
          // Each drawn target names every answer it needs, including asks and the refused check.
          const comments = `/api/v1/issues/${seed.key}/comments`;
          const messages = `/api/v1/issues/${seed.key}/messages`;
          const asks = `/api/v1/issues/${seed.key}/asks?state=all`;
          const refused = `/api/v1/issues/${seed.key}/results?check=${refusedCheck}&results=none`;
          return {
            input: detailControl,
            scope: "body",
            reads,
            chainedReads: [
              { path: refused, after: events },
              {
                path: "/api/v1/agents/states?id=issue-layout-planner&id=legion-daemon%3ALAY",
                after: events,
              },
              ...prReads.slice(1).map((path) => ({ path, after: [pull] })),
            ],
            paints: [
              p("[data-history-item]", FIRST_LOAD_WORDS.history, [comments]),
              framePaint(
                `[data-testid="issue-pins"] [data-pin="message:${seed.pinnedMessage}"]`,
                FIRST_LOAD_WORDS.pinnedMessage,
                [messages]
              ),
              view === "plan"
                ? framePaint(
                    `[data-testid="issue-pins"] [data-pin="ask:${seed.pinnedAsk}"]`,
                    FIRST_LOAD_WORDS.pinnedAsk,
                    [asks]
                  )
                : heldPaint(
                    `[data-testid="issue-pins"] [data-pin="ask:${seed.pinnedAsk}"]`,
                    FIRST_LOAD_WORDS.pinnedAsk
                  ),
              framePaint("[data-event-seq]", FIRST_LOAD_WORDS.refused, [refused]),
            ],
            async press() {
              // This probe checks Files in the opening commit. It supplies no answer→rows time.
              await page.evaluate(() => {
                const state = { seen: false, text: "" };
                (window as Window & { __firstLoadFiles?: typeof state }).__firstLoadFiles = state;
                const frame = () => {
                  const files = document.querySelector<HTMLElement>('[data-testid="issue-files"]');
                  if (files === null || files.getClientRects().length === 0)
                    requestAnimationFrame(frame);
                  else {
                    state.seen = true;
                    state.text = files.textContent ?? "";
                  }
                };
                requestAnimationFrame(frame);
              });
              await page.locator(detailControl).click();
            },
            async drawn() {
              await expect(marginShell(page)).toBeVisible();
              await expect(historyPanel(page)).toContainText(FIRST_LOAD_WORDS.history);
              await expect(historyPanel(page)).toContainText(FIRST_LOAD_WORDS.refused);
              await expect(page.getByTestId("issue-pins")).toContainText(
                FIRST_LOAD_WORDS.pinnedAsk
              );
              await expect(page.getByTestId("issue-pins")).toContainText(
                FIRST_LOAD_WORDS.pinnedMessage
              );
              await expect
                .poll(() =>
                  page.evaluate(
                    () =>
                      (window as Window & { __firstLoadFiles?: { seen: boolean; text: string } })
                        .__firstLoadFiles
                  )
                )
                .toMatchObject({ seen: true });
              const opening = await page.evaluate(
                () =>
                  (window as Window & { __firstLoadFiles?: { text: string } }).__firstLoadFiles
                    ?.text ?? ""
              );
              expect(opening).toContain(`v${versions}`);
              await expect(page.getByTestId("issue-files")).toContainText(`v${versions}`);
              await expect(historyPanel(page)).not.toContainText(FIRST_LOAD_WORDS.earlier);
            },
          };
        },
      };
    },
  };
}

function earlierAct(addressed = false): FirstLoadAct {
  return {
    id: addressed ? "addressed-earlier" : "earlier-results",
    title: addressed
      ? "a link to a check with earlier results reads them at the press"
      : "N earlier results on Verification reads that check and draws both earlier bodies",
    readOnly: true,
    async prepare(page, sharedSeed) {
      const seed = sharedSeed ?? (await seedFirstLoad());
      const id = blockNode(seed.verificationSlug, seed.checks.passed);
      return {
        key: seed.key,
        path: `${viewPath(seed.key, "verification")}${addressed ? `#b-${seed.checks.passed}` : ""}`,
        async ready() {
          const row = page.locator(`[data-verification-check][data-node-id="${id}"]`).first();
          await expect(row).toContainText(FIRST_LOAD_WORDS.latest);
          const control = row.locator("[data-verification-earlier]");
          await expect(control).toHaveText("2 earlier results");
          await expect(control).toHaveAttribute("aria-expanded", "false");
          await expect(row).not.toContainText(FIRST_LOAD_WORDS.earlier);
          if (addressed) await expect(row).toBeVisible();
          await control.scrollIntoViewIfNeeded();
          const read = `/api/v1/issues/${seed.key}/results?check=${seed.checks.passed}`;
          return {
            input: `[data-verification-check][data-node-id="${id}"] [data-verification-earlier]`,
            scope: `[data-verification-check][data-node-id="${id}"]`,
            reads: [read],
            paints: [
              p(
                `[data-verification-result][data-node-id="${seed.earlierResult}"] [data-node-words]`,
                FIRST_LOAD_WORDS.earlier,
                [read]
              ),
            ],
            press: () => control.click(),
            async drawn() {
              await expect(control).toHaveAttribute("aria-expanded", "true");
              await expect(row).toContainText(FIRST_LOAD_WORDS.earlier);
              await expect(row.locator("[data-verification-result]")).toHaveCount(3);
            },
          };
        },
      };
    },
  };
}

/** Literal references of the seeded target views, independently of production's tree walker: the
 *  one names read each view's tree sends, under `cited=include`, so what its blocks' words cite -
 *  the cited document a requirement's words name on Spec and Verification - is named in it. */
function transitionNames(
  seed: FirstLoadSeed,
  to: "conversation" | "spec" | "verification" | "decisions"
): string[] {
  const root = `dispatch://${seed.key}`;
  const statements = [
    "r1",
    "r2",
    "r3",
    "r4",
    "r5",
    "r6",
    "r7",
    "r8",
    "r9",
    "r10",
    "r11",
    "r12",
    "r-cites",
  ].map((id) => `${root}/spec#b-${id}`);
  const cited = `${root}/artifact/${seed.documents.cited}`;
  // addDocumentBlocks keeps the summary callout at /artifact/<slug>, unlike requirements.
  const summary = `${root}/artifact/${seed.specSlug}#b-summary`;
  const decisions = seed.decisions.map((id) => `${root}/spec#b-${id}`);
  const asks = [
    `${root}/ask/${seed.answeredAskId}`,
    `${root}/ask/${seed.openQuestion.askId}`,
    `${root}/ask/${seed.pinnedAsk}`,
    `${root}/ask/${seed.specDecisionAskId}`,
  ];
  if (to === "spec")
    return [treeNamesPath([root, summary, ...statements, `${root}/ask/${seed.answeredAskId}`])];
  if (to === "verification") return [treeNamesPath([root, ...statements])];
  if (to === "decisions")
    return [
      treeNamesPath([
        root,
        ...decisions,
        ...asks,
        ...["r1", "r2", "r3", "r4", "r5", "r6", "r9"].map((id) => `${root}/spec#b-${id}`),
      ]),
    ];
  return [
    treeNamesPath([
      root,
      summary,
      ...statements,
      cited,
      // Opening the waiting question also draws the answered ask's decision.
      ...decisions,
      ...asks,
      ...["c2", "c3", "c4", "c5"].map((id) => `${root}/artifact/${seed.verificationSlug}#b-${id}`),
      // Task 2's needs chip names task 1, even though task 1's own row is folded away.
      ...["t1", "t2", "t3", "t4", "t5", "t9"].map(
        (id) => `${root}/artifact/${seed.planSlug}#b-${id}`
      ),
      ...seed.comments.threads.map((id) => `${root}/comment/${id}`),
      `${root}/comment/${seed.comments.anchored}`,
      `${root}/message/${seed.messages.root}`,
    ]),
  ];
}

function viewAct(
  from: "spec" | "plan",
  to: "conversation" | "spec" | "verification" | "decisions"
): FirstLoadAct {
  return {
    id: `${from}-to-${to}`,
    title: `${from === "spec" ? "Spec" : "Plan"} to ${to[0]?.toUpperCase()}${to.slice(1)} sends its missing whole reads and draws the answer`,
    readOnly: true,
    async prepare(page, sharedSeed) {
      const seed = sharedSeed ?? (await seedFirstLoad());
      const paths =
        to === "conversation"
          ? [
              "comments",
              "messages?outline=true",
              "results?results=standing",
              ...(from === "plan" ? ["asks?state=all", "coverage"] : ["coverage"]),
            ]
          : to === "verification"
            ? ["results?results=drawn"]
            : to === "spec"
              ? ["asks?state=all"]
              : ["asks?state=all"];
      return {
        key: seed.key,
        path: viewPath(seed.key, from),
        async ready() {
          const input = await viewControl(page, to);
          const personCell = `[data-spec-cell][data-said="you"][data-spec-statements~="${seed.specSlug}#b-r9"]`;
          const names = transitionNames(seed, to);
          const reads = [
            ...issueReads(seed.key, paths),
            ...names,
            ...(to === "conversation"
              ? issueReads(seed.key, ["events?limit=1&order=desc&fields=marks"])
              : []),
            // Conversation's opening question and Decisions both mount a thread read mark.
            ...(to === "decisions" || to === "conversation"
              ? [`/api/v1/me/replies?issue=${seed.key}&limit=200`]
              : []),
            // Verification's Author reads cached titles through useAgentText, never AgentName.
          ];
          const text =
            to === "conversation"
              ? "Thread 1 opens here."
              : to === "spec"
                ? "Requirement 9 of the redesign"
                : to === "verification"
                  ? FIRST_LOAD_WORDS.latest
                  : "All of them.";
          const required =
            to === "conversation"
              ? issueReads(seed.key, ["comments"])
              : to === "spec"
                ? [names[0] ?? ""]
                : to === "verification"
                  ? issueReads(seed.key, ["results?results=drawn"])
                  : issueReads(seed.key, ["asks?state=all"]);
          return {
            input,
            scope: "[data-issue-page]",
            reads,
            chainedReads: names.map((path) => ({ path, after: issueReads(seed.key, paths) })),
            paints: [
              p("[data-node-row]", text, required),
              ...(to === "spec"
                ? [
                    framePaint(
                      `${personCell} [data-spec-quote]`,
                      "“All of them.”",
                      issueReads(seed.key, ["asks?state=all"])
                    ),
                  ]
                : []),
            ],
            press: () => pressView(page, to),
            async drawn() {
              await expect(
                page
                  .locator(`[data-${to === "conversation" ? "issue-tree" : `${to}-body`}]`)
                  .or(page.getByRole("tree", { name: "Issue tree", exact: true }))
                  .first()
              ).toBeVisible();
              await expect(page.locator("[data-issue-page]")).toContainText(text);
              if (to === "spec") {
                await expect(page.locator("[data-spec-body]")).toContainText(
                  "Draw the tree from one read"
                );
                const cell = page.locator(personCell);
                await expect(cell).toHaveCount(1);
                await expect(cell.locator("[data-spec-quote]")).toBeVisible();
                await expect(cell.locator("[data-spec-quote]")).toHaveText("“All of them.”");
                await expect(cell.locator("[data-spec-whole]")).toHaveAttribute(
                  "href",
                  `/issues/${seed.key}/asks/${seed.specDecisionAskId}?issue_page=new`
                );
              }
            },
          };
        },
      };
    },
  };
}

const unfold: FirstLoadAct = {
  id: "conversation-results",
  title:
    "Conversation's check unfold reads result bodies only when they are drawn, including the phone counted line",
  readOnly: true,
  async prepare(page, sharedSeed) {
    const seed = sharedSeed ?? (await seedFirstLoad());
    const id = blockNode(seed.verificationSlug, seed.checks.passed);
    return {
      key: seed.key,
      path: viewPath(seed.key, "conversation"),
      async ready() {
        const parentId = blockNode(seed.specSlug, seed.requirements[0] ?? "");
        const parent = nodeRow(page, parentId).first();
        const parentFold = parent.locator("[data-node-bullet]");
        if ((await expandedState("the first requirement", parentFold)) === "shut")
          await parentFold.click();
        const row = nodeRow(page, id).first();
        const phone = (page.viewportSize()?.width ?? 1440) < 768;
        if (phone) {
          // The outline is flat: the counted descendants stand directly after their own row.
          const descendants = page.locator(
            `[data-node-row][data-node-id="${parentId}"] + [data-branch-more] button`
          );
          if (
            (await settledState("the first requirement's check", [
              ["drawn", row],
              ["counted", descendants],
            ])) === "counted"
          ) {
            await expect(descendants).toHaveCount(1);
            await descendants.click();
          }
        }
        await expect(row).toBeVisible();
        const control = row.locator("[data-node-bullet]");
        await expect(control).toHaveAttribute("aria-expanded", "false");
        const read = `/api/v1/issues/${seed.key}/results?check=${seed.checks.passed}`;
        const countedResults = `[data-node-row][data-node-id="${id}"] + [data-branch-more] button`;
        if (phone) {
          const before = watchApiRequests(page);
          await control.click();
          await expect(page.locator(countedResults)).toHaveCount(1);
          await expect(page.locator(countedResults)).toBeVisible();
          expect(
            before.requests.filter(({ method, path }) => method === "GET" && path === read)
          ).toEqual([]);
        }
        const acted = phone ? page.locator(countedResults) : control;
        await acted.scrollIntoViewIfNeeded();
        return {
          input: phone ? countedResults : `[data-node-id="${id}"] [data-node-bullet]`,
          scope: "[data-issue-page]",
          reads: [read],
          paints: [
            p(
              `[data-node-id="${seed.earlierResult}"] [data-node-words]`,
              FIRST_LOAD_WORDS.earlier,
              [read]
            ),
          ],
          press: () => acted.click(),
          async drawn() {
            await expect(nodeRow(page, seed.earlierResult)).toContainText(FIRST_LOAD_WORDS.earlier);
          },
        };
      },
    };
  },
};

const mention: FirstLoadAct = {
  id: "mention-picker",
  title:
    "the mention picker reads all agents and draws an eligible agent absent from the named answer",
  async prepare(page) {
    const seed = await seedFirstLoad();
    await setLiveSessions([
      { session_id: "issue-layout-planner", title: "Planner (issue layout)" },
      { session_id: "issue-layout-reviewer", title: "Reviewer (issue layout)" },
      { session_id: "issue-layout-tester", title: "Tester (issue layout)" },
      { session_id: "first-load-eligible", title: "Eligible only in the whole list" },
    ]);
    return {
      key: seed.key,
      path: viewPath(seed.key, "conversation"),
      async ready() {
        const field = composerField(page);
        await expect(field).toBeVisible();
        await field.focus();
        const reads = [
          "/api/v1/agents",
          `/api/v1/issues/${seed.key}/collaborators`,
          "/api/v1/users",
        ];
        return {
          omittedAgent: "first-load-eligible",
          input: '[data-testid="issue-composer"] textarea',
          scope: '[role="listbox"][aria-label="References"]',
          reads,
          paints: [p('[role="option"]', "Eligible only in the whole list", ["/api/v1/agents"])],
          press: () => field.press("@"),
          async drawn() {
            await expect(
              refPicker(page).getByRole("option", { name: /Eligible only in the whole list/ })
            ).toBeVisible();
          },
        };
      },
    };
  },
};

const newThread: FirstLoadAct = {
  id: "new-thread",
  title:
    "Threads' New thread reads all agents and draws an eligible agent absent from the named answer",
  async prepare(page) {
    const seed = await seedThreads();
    await seedParties(seed);
    // ThreadList prints roles through cached text names; the mounted claim observes named agents.
    await claimIssue(seed.key, {
      as: "agent",
      actor: { kind: "session", id: LIVE_PLANNER.session_id },
    });
    await setLiveSessions([
      LIVE_PLANNER,
      {
        session_id: "first-load-eligible",
        title: "Eligible only in the whole list",
        capabilities: ["aside"],
      },
    ]);
    return {
      key: seed.key,
      path: viewPath(seed.key, "threads"),
      async ready() {
        await expect(threadsList(page)).toBeVisible();
        const reads = ["/api/v1/agents", `/api/v1/issues/${seed.key}/collaborators`];
        return {
          omittedAgent: "first-load-eligible",
          input: "[data-thread-list] button",
          scope: "[data-new-thread]",
          reads,
          paints: [
            p("[data-thread-party]", "Eligible only in the whole list", [
              "/api/v1/agents",
              `/api/v1/issues/${seed.key}/collaborators`,
            ]),
          ],
          press: () =>
            threadsList(page).getByRole("button", { name: NEW_THREAD, exact: true }).click(),
          async drawn() {
            await expect(
              newThreadPanel(page).locator('[data-thread-party="session:first-load-eligible"]')
            ).toBeVisible();
          },
        };
      },
    };
  },
};

/** All keeps already-read records in the same list. These acts isolate partial-to-whole loading,
 * not the independent dwell/read-mark behavior, which the existing Threads rows cover. */
async function prepareReadPartialRecord(key: string, root: string): Promise<void> {
  const unread = await listMyReplies({ issue: key, state: "unread" });
  const row = unread.rows?.find((row) => row.thread_id === root);
  if (row !== undefined) await markThreadRead(root, row.reply.created_at);
  expect(
    (await listMyReplies({ issue: key, state: "unread" })).rows?.map((row) => row.thread_id) ?? []
  ).not.toContain(root);
}

const thread: FirstLoadAct = {
  id: "partial-thread",
  title: "a partial Threads record opens and unfolds its own reply words, not their quoted words",
  async prepare(page) {
    const seed = await seedThreads();
    await createComment(
      seed.key,
      {
        body: "The quoting reply keeps its own answer after the quote.",
        reply_to: seed.comments.textQuote,
      },
      asPlanner
    );
    await prepareReadPartialRecord(seed.key, seed.comments.text);
    return {
      key: seed.key,
      path: viewPath(seed.key, "threads"),
      async ready() {
        const root = seed.comments.text;
        await expect(threadRow(page, root)).toBeVisible();
        const read = `/api/v1/comments/${root}`;
        return {
          input: `[data-thread-row="${root}"] a`,
          scope: "[data-thread-record]",
          reads: [read, `/api/v1/me/replies?issue=${seed.key}&limit=200`],
          paints: [
            p(
              `[data-thread-entry="${seed.comments.textReply}"]`,
              "Yes, the larger id comes first.",
              [read]
            ),
            p(`[data-thread-entry="${seed.comments.textQuote}"]`, "Which id, the root's?", [read]),
          ],
          press: () => threadRow(page, root).getByRole("link").click(),
          async drawn() {
            await expect(openedRecord(page)).toHaveAttribute("data-thread-record", root);
            await expect(recordEntry(page, seed.comments.textReply)).toBeVisible();
            await expect(recordEntry(page, seed.comments.textQuote)).toBeVisible();
            await expect(recordEntry(page, seed.comments.textQuote)).toContainText(
              "Which id, the root's?"
            );
            await expect(recordEntry(page, seed.comments.textQuote)).not.toContainText("larger id");
            await expect(openedRecord(page)).not.toHaveAttribute("aria-busy", "true");
          },
        };
      },
    };
  },
};

function partialFamilyAct(kind: "message" | "ask"): FirstLoadAct {
  return {
    id: `partial-${kind}`,
    title: `a partial Threads ${kind} record reads its whole thread only when opened`,
    async prepare(page) {
      const seed = await seedThreads();
      const root = kind === "message" ? seed.messages.first : seed.asks.open;
      const reply = kind === "message" ? seed.messages.firstAgentReply : seed.asks.openReply;
      const words = kind === "message" ? "Yes, each author once." : "Which threads does it begin?";
      const read = `/api/v1/${kind === "message" ? "messages" : "asks"}/${root}`;
      await prepareReadPartialRecord(seed.key, root);
      return {
        key: seed.key,
        path: viewPath(seed.key, "threads"),
        async ready() {
          await expect(threadRow(page, root)).toBeVisible();
          return {
            input: `[data-thread-row="${root}"] a`,
            scope: "[data-thread-record]",
            reads: [read, `/api/v1/me/replies?issue=${seed.key}&limit=200`],
            paints: [p(`[data-thread-entry="${reply}"]`, words, [read])],
            press: () => threadRow(page, root).getByRole("link").click(),
            async drawn() {
              await expect(openedRecord(page)).toHaveAttribute("data-thread-record", root);
              await expect(recordEntry(page, reply)).toContainText(words);
            },
          };
        },
      };
    },
  };
}

function tileAct(next: boolean): FirstLoadAct {
  return {
    id: next ? "next-twenty" : "tile",
    title: next
      ? "Statements met's next twenty reads and names only entries 21 to 25"
      : "Statements met opens twenty of 25 met statements and reads no name past twenty",
    async prepare(page) {
      const seed = await seedMetStatements(await mainHolds());
      const displayed = seed.metWords.map((words) =>
        words.length > 60 ? `${words.slice(0, 60)}…` : words
      );
      return {
        key: seed.key,
        path: viewPath(seed.key, "dashboard"),
        async ready() {
          const tile = page.getByRole("button", { name: /^Statements met/ });
          await expect(tile).toContainText("25");
          const list = page.getByRole("list", { exact: true, name: TILES.met });
          if (next) {
            await tile.click();
            await expect(list.getByRole("listitem")).toHaveCount(20);
            for (const words of displayed.slice(0, 20)) await expect(list).toContainText(words);
          }
          const entries = next ? displayed.slice(20) : displayed.slice(0, 20);
          const refs = next ? seed.metRefs.slice(20) : seed.metRefs.slice(0, 20);
          const read = namesPath(refs);
          const control = next ? page.getByRole("button", { name: /^Show the next 20/ }) : tile;
          await control.scrollIntoViewIfNeeded();
          return {
            input: next
              ? "[data-dashboard] button"
              : '[data-dashboard] button[aria-expanded="false"]',
            scope: "[data-dashboard]",
            reads: [read],
            paints: entries.map((words) => framePaint("li", words, [read])),
            press: () => control.click(),
            async drawn() {
              await expect(list.getByRole("listitem")).toHaveCount(next ? 25 : 20);
              for (const words of entries) await expect(list).toContainText(words);
              if (!next)
                for (const words of displayed.slice(20))
                  await expect(list).not.toContainText(words);
            },
          };
        },
      };
    },
  };
}

const five: FirstLoadAct = {
  id: "next-five",
  title: "Show the next five reads and draws the newly shown items' names",
  async prepare(page) {
    const seed = await seedDashboard(await mainHolds());
    return {
      key: seed.key,
      path: viewPath(seed.key, "dashboard"),
      async ready() {
        const waiting = waitingOf(page.locator("[data-dashboard]"));
        await expect(itemsOf(waiting)).toHaveCount(5);
        const read = namesPath([
          `dispatch://${seed.key}/spec#b-r1`,
          `dispatch://${seed.key}/spec#b-r3`,
          `dispatch://${seed.key}/spec#b-r4`,
        ]);
        await nextFive(waiting).scrollIntoViewIfNeeded();
        return {
          input: "[data-dashboard] button",
          scope: "[data-dashboard]",
          reads: [read],
          paints: [
            framePaint(
              `[data-testid="dashboard-item-decision-${seed.decisions.first.id}"]`,
              "Dashboard lists what waits on the person, newest first.",
              [read]
            ),
          ],
          press: () => nextFive(waiting).click(),
          async drawn() {
            await expect(itemsOf(waiting)).toHaveCount(seed.items.length);
            await expect(waiting).toContainText("What does the line say when nothing waits?");
            await expect(waiting).toContainText(
              "Dashboard lists what waits on the person, newest first."
            );
          },
        };
      },
    };
  },
};

function replyAct(place: "conversation" | "history" | "threads"): FirstLoadAct {
  return {
    id: `reply-${place}`,
    title: `Reply from ${place === "history" ? "Details history" : place === "threads" ? "an opened Threads record" : "Conversation"} uses the held post and sends no read`,
    attributeScheduledReads: place === "history",
    readOnly: place !== "history",
    // Threads Reply opens the agent registry, so it still has a moved read to time.
    unboundedTiming: place !== "threads",
    async prepare(page, sharedSeed) {
      const seed = sharedSeed ?? (await seedFirstLoad());
      return {
        key: seed.key,
        path: viewPath(seed.key, place === "threads" ? "threads" : "conversation"),
        async ready() {
          let input: string;
          let press: () => Promise<void>;
          let source: string;
          if (place === "history") {
            const opening = watchApiRequests(page);
            const stepsPath = `/api/v1/issues/${seed.key}/steps`;
            const bodiesPath = `/api/v1/issues/${seed.key}/handoffs/bodies`;
            const stepsAnswers: number[] = [];
            const bodies: number[] = [];
            const answered = (response: Response) => {
              if (response.request().method() !== "GET") return;
              const { pathname } = new URL(response.url());
              if (pathname === stepsPath) stepsAnswers.push(response.status());
              if (pathname === bodiesPath) bodies.push(response.status());
            };
            page.on("response", answered);
            await page.locator(detailControl).click();
            await expect(historyItem(page, seed.pinnedMessage)).toContainText(
              FIRST_LOAD_WORDS.pinnedMessage
            );
            await expect
              .poll(() => opening.requests.some(({ path }) => path.endsWith("/steps")))
              .toBe(true);
            const control = historyItem(page, seed.pinnedMessage).getByRole("button", {
              exact: true,
              name: "Reply",
            });
            // A real click first scrolls this entry into view. Do that before the one load
            // settle, so the handoff bodies it brings near the drawer are read, answered and
            // settled with the opening's own reads, before the no-read boundary.
            await control.scrollIntoViewIfNeeded();
            await expect(control).toBeInViewport();
            await nextFrames(page);
            // Establish the independent schedule before the boundary: the catch-up group Details
            // registered sends its own 2 s steps read, and that read answers, inside readiness.
            // The window then holds the group's 5 s read, and the boundary never races the 2 s.
            const twoSecondRead = () =>
              page.evaluate((steps) => {
                const snapshot = window.__dispatchScheduledReads?.read();
                if (snapshot === undefined)
                  throw new Error("Scheduled read tracker was not installed");
                const timers = new Map(snapshot.timers.map((timer) => [timer.id, timer]));
                const intact = snapshot.groups.filter(
                  (group) =>
                    group.producer === "history-catch-up" &&
                    group.timerIds.every((id) => timers.get(id)?.clearedAt === null)
                );
                const timer = timers.get(intact[0]?.timerIds[0] ?? -1);
                if (intact.length !== 1 || timer?.delayMs !== 2_000)
                  throw new Error(`Readiness found ${intact.length} live catch-up groups, not one`);
                const reads = snapshot.fetches.filter(
                  (fetch) => fetch.method === "GET" && fetch.path === steps
                );
                const sent = reads.some((fetch) => fetch.timerId === timer.id);
                return {
                  dueInMs: timer.scheduledAt + timer.delayMs - performance.now(),
                  readsOnceSent: sent ? reads.length : 0,
                };
              }, stepsPath);
            const boundMs =
              Math.ceil(Math.max(0, (await twoSecondRead()).dueInMs)) + CATCH_UP_TIMER_MARGIN_MS;
            await expect
              .poll(
                async () => {
                  const { readsOnceSent } = await twoSecondRead();
                  return readsOnceSent > 0 && stepsAnswers.length >= readsOnceSent;
                },
                {
                  message: `The catch-up's 2 s steps read was not sent and answered within ${boundMs} ms`,
                  intervals: [100],
                  timeout: boundMs,
                }
              )
              .toBe(true);
            await expectLoadSettled(opening);
            page.off("response", answered);
            expect(
              bodies.length > 0 && bodies.every((status) => status === 200),
              `The scroll's handoffs/bodies read did not answer inside readiness: ${JSON.stringify(bodies)}`
            ).toBe(true);
            expect(
              stepsAnswers.every((status) => status === 200),
              `A steps read did not answer 200 inside readiness: ${JSON.stringify(stepsAnswers)}`
            ).toBe(true);
            input = `[data-history-item="${seed.pinnedMessage}"] button`;
            press = () => control.click();
            source = FIRST_LOAD_WORDS.pinnedMessage;
          } else if (place === "threads") {
            await expect(threadRow(page, seed.comments.threads[0] ?? "")).toBeVisible();
            await threadRow(page, seed.comments.threads[0] ?? "")
              .getByRole("link")
              .click();
            await expect(recordEntry(page, seed.comments.threads[0] ?? "")).toContainText(
              "Thread 1 opens here."
            );
            const control = recordEntry(page, seed.comments.threads[0] ?? "").getByRole("button", {
              name: "Reply",
              exact: true,
            });
            input = "[data-thread-entry] button";
            press = () => control.click();
            source = "Thread 1 opens here.";
          } else {
            const row = nodeRow(page, seed.comments.threads[0] ?? "").first();
            await row.focus();
            await expect(row).toContainText("Thread 1 opens here.");
            input = `[data-node-id="${seed.comments.threads[0]}"] [data-row-act="reply"]`;
            press = () => rowAct(row, "reply").click();
            source = "Thread 1 opens here.";
          }
          return {
            input,
            scope: "body",
            reads: place === "threads" ? ["/api/v1/agents"] : [],
            paints: [],
            press,
            async drawn() {
              const field =
                place === "threads"
                  ? openedRecord(page).locator("textarea:visible").first()
                  : composerField(page);
              await expect(field).toBeFocused();
              await expect(
                place === "history" ? marginShell(page) : page.locator("[data-issue-page]")
              ).toContainText(source);
              if (place === "conversation")
                await expect(composerTarget(page)).toContainText("alice");
            },
            ...(place !== "history"
              ? {}
              : {
                  async after() {
                    const body = "The history reply preserves the root target and delivery.";
                    await composerField(page).fill(body);
                    await composerField(page).press("Enter");
                    await expect
                      .poll(async () => {
                        const threads = await listIssueMessages(seed.key);
                        const reply = threads
                          .flatMap((thread) => thread.replies ?? [])
                          .find((reply) => reply.body === body);
                        return reply === undefined
                          ? undefined
                          : {
                              in_reply_to: reply.in_reply_to,
                              target: reply.target,
                              delivery: reply.deliveries?.find((attempt) => attempt.attempt === 1)
                                ?.delivery,
                            };
                      })
                      .toMatchObject({
                        in_reply_to: seed.pinnedMessage,
                        target: "session:issue-layout-reviewer",
                        delivery: "aside",
                      });
                  },
                }),
          };
        },
      };
    },
  };
}

const treeNames: FirstLoadAct = {
  id: "tree-unfold-names",
  title: "a Conversation unfold draws a held reply body and reads its newly visible citation name",
  async prepare(page) {
    const seed = await seedFirstLoad();
    const cited = await createIssue({
      project: "LAY",
      title: "A citation named only by the unfold",
      spec: statementBlock("r-unfold", "Unfold-only name."),
    });
    const reference = `dispatch://${cited.key}/spec#b-r-unfold`;
    const root = seed.comments.threads[0];
    if (root === undefined) throw new Error("The unfold fixture holds no comment head");
    const body = `Held words cite ${reference}.`;
    const reply = await createComment(seed.key, { body, reply_to: root });
    // Scrolling to the unfold can expose the outline's end. Seed the read mark so its dwell
    // cannot send an unrelated state refresh inside this act's request window.
    await putIssueState(
      seed.key,
      { last_read_seq: (await getIssue(seed.key)).last_seq },
      { login: "alice" }
    );
    const held = page
      .waitForResponse((response) => {
        const url = new URL(response.url());
        return (
          response.request().method() === "GET" &&
          url.pathname === `/api/v1/issues/${seed.key}/comments` &&
          url.search === ""
        );
      })
      .then(async (response) => {
        const rows: unknown = await response.json();
        if (!Array.isArray(rows)) throw new Error("The whole comments read did not hold a list");
        expect(
          rows.find((row) => typeof row === "object" && row !== null && row.id === reply.id)
        ).toMatchObject({ id: reply.id, body });
      });
    return {
      key: seed.key,
      path: viewPath(seed.key, "conversation"),
      async ready() {
        await held;
        const head = nodeRow(page, root).first();
        const fold = head.locator("[data-node-bullet]");
        await expect(fold).toHaveAttribute("aria-expanded", "false");
        const read = namesPath([
          reference,
          ...[seed.comments.replies[0], seed.comments.replies[2], reply.id].map(
            (id) => `dispatch://${seed.key}/comment/${id}`
          ),
        ]);
        const phone = (page.viewportSize()?.width ?? 1440) < 768;
        if (phone) {
          const before = watchApiRequests(page);
          await fold.click();
          await expect(page.locator("[data-branch-more] button").first()).toBeVisible();
          expect(before.requests.filter(({ path }) => path === read)).toEqual([]);
        }
        const control = phone ? page.locator("[data-branch-more] button").first() : fold;
        await control.scrollIntoViewIfNeeded();
        const words = `[data-node-id="${reply.id}"] [data-node-words]`;
        return {
          input: phone
            ? "[data-branch-more] button"
            : `[data-node-id="${root}"] [data-node-bullet]`,
          scope: "[data-issue-page]",
          reads: [read, `/api/v1/references?to=${encodeURIComponent(reference)}`],
          paints: [p(words, "Held words cite", []), framePaint(words, "Unfold-only name.", [read])],
          press: () => control.click(),
          async drawn() {
            await expect(nodeRow(page, reply.id)).toContainText("Held words cite");
            await expect(nodeRow(page, reply.id)).toContainText("Unfold-only name.");
          },
        };
      },
    };
  },
};

export const FIRST_LOAD_ACTS: readonly FirstLoadAct[] = [
  detailsAct("spec"),
  detailsAct("plan"),
  viewAct("spec", "conversation"),
  earlierAct(),
  earlierAct(true),
  unfold,
  treeNames,
  mention,
  newThread,
  tileAct(false),
  tileAct(true),
  five,
  thread,
  partialFamilyAct("message"),
  partialFamilyAct("ask"),
  ...(["spec", "verification", "decisions", "conversation"] as const).map((to) =>
    viewAct("plan", to)
  ),
  replyAct("conversation"),
  replyAct("history"),
  replyAct("threads"),
];

/** Real answers only. The pending-load variant holds a shell read's actual response, not an
 * invented answer. It releases that read after the act's required content has drawn. */
export async function runFirstLoadAct(
  page: Page,
  act: FirstLoadAct,
  info: TestInfo,
  timing: boolean,
  pending = false,
  variant?: {
    readonly viewport: { readonly width: number; readonly height: number };
    readonly rate: number;
  },
  sharedSeed?: FirstLoadSeed
): Promise<void> {
  if (timing && variant === undefined)
    throw new Error("A timed act requires an explicit viewport and CPU rate");
  const viewport =
    variant?.viewport ??
    (info.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 });
  await page.setViewportSize(viewport);
  const cpu = timing ? await page.context().newCDPSession(page) : undefined;
  let release = () => {};
  let held = false;
  try {
    await cpu?.send("Emulation.setCPUThrottlingRate", { rate: variant?.rate ?? 1 });
    if (timing) await page.addInitScript(installActTiming);
    if (act.attributeScheduledReads === true) await page.addInitScript(installScheduledReadTracker);
    const start = await act.prepare(page, sharedSeed);
    const gate = Promise.withResolvers<void>();
    release = gate.resolve;
    if (pending) {
      await page.route("**/api/v1/credential-requests?approver=me", async (route) => {
        const response = await route.fetch();
        held = true;
        await gate.promise;
        await route.fulfill({ response });
      });
    }
    // Settle every other initial API read while the selected real shell read stays out. This
    // is only a prerequisite clock. It contributes no interval to the timing evidence.
    const initialInFlight = new Set<Request>();
    let lastInitialAnswer = Date.now();
    const agentAnswers: Promise<unknown>[] = [];
    const namedRows: unknown[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname.startsWith("/api/") && url.pathname !== "/api/v1/credential-requests")
        initialInFlight.add(request);
    });
    const finished = (request: Request) => {
      if (initialInFlight.delete(request)) lastInitialAnswer = Date.now();
    };
    page.on("requestfinished", finished);
    page.on("requestfailed", finished);
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (url.pathname === "/api/v1/agents" && url.search !== "")
        agentAnswers.push(
          response.json().then((rows: unknown) => {
            if (!Array.isArray(rows)) throw new Error("Named agents did not answer a list");
            namedRows.push(...rows);
          })
        );
    });
    const traffic = watchApiRequests(page);
    await gotoIssue(page, start.path);
    const ready = await start.ready();
    if (pending)
      await expect
        .poll(
          () =>
            held && initialInFlight.size === 0 && Date.now() - lastInitialAnswer >= LOAD_QUIET_MS,
          { message: "The non-held initial reads never settled beside the outstanding read" }
        )
        .toBe(true);
    else await expectLoadSettled(traffic);
    const initial = traffic.requests
      .filter(({ method }) => method === "GET")
      .map(({ path }) => path);
    if (ready.omittedAgent !== undefined) {
      await Promise.all(agentAnswers);
      expect(agentAnswers.length, "The named-agent answer was never exercised").toBeGreaterThan(0);
      expect(namedRows, "The named-agent answer must contain a seeded session").not.toEqual([]);
      expect(
        namedRows.some(
          (row) =>
            typeof row === "object" &&
            row !== null &&
            "session_id" in row &&
            row.session_id === ready.omittedAgent
        )
      ).toBe(false);
      expect(initial.some((path) => path === "/api/v1/agents")).toBe(false);
      expect(
        initial
          .filter((path) => path.startsWith("/api/v1/agents?"))
          .every(
            (path) =>
              !new URL(path, "http://test.invalid").searchParams
                .getAll("id")
                .includes(ready.omittedAgent ?? "")
          )
      ).toBe(true);
    }
    // Every cold deferred read must really be absent before the act.
    for (const path of ready.reads)
      expect(initial, `Deferred read sent before ${act.title}: ${path}`).not.toContain(path);
    if (act.attributeScheduledReads === true) {
      await page.evaluate(() => {
        if (window.__dispatchScheduledReads === undefined)
          throw new Error("Scheduled read tracker was not installed");
        window.__dispatchScheduledReads.markActStart();
      });
    }
    traffic.reset();
    if (timing)
      await armAct(page, {
        input: ready.input,
        scope: ready.scope,
        reads: ready.reads,
        paints: ready.paints,
        chainedReads: ready.chainedReads,
      });
    const observationStartedAt = Date.now();
    await ready.press();
    // The instrument's own record ends this wait, in the page and with no polling, so the
    // Playwright assertions of `drawn()` start after the paints the act is timed to. Its answer
    // decides nothing: `drawn()` and `judgeActTiming` below still do.
    if (timing) await waitForActPainted(page, 15_000);
    await ready.drawn();
    release();
    if (act.attributeScheduledReads === true) {
      // Observe the existing quiet interval from the press, even when it sends no request.
      // This is the act/control absence window, not a delay before Reply or a timer-dependent wait.
      await expectLoadSettled({
        ...traffic,
        quietFor: (ms) => Date.now() - observationStartedAt >= ms && traffic.quietFor(ms),
      });
    } else await expectLoadSettled(traffic);
    const recordedGets = traffic.requests
      .filter(({ method }) => method === "GET")
      .map(({ path }) => path);
    let actGets = recordedGets;
    let independentSteps = 0;
    // The timing record ends where the attribution's does: both are read in one page turn, so a
    // scheduled read that starts after network quiet is in neither, never judged by one alone.
    let timed: ActSnapshot | undefined;
    if (act.attributeScheduledReads === true) {
      // Read the completed act's recorded fetch provenance after network quiet; every request has already settled.
      const read = await page.evaluate((withTiming) => {
        if (window.__dispatchScheduledReads === undefined)
          throw new Error("Scheduled read tracker was not installed");
        if (withTiming && window.__dispatchActTiming === undefined)
          throw new Error("Act Timing observers were not installed");
        return {
          timed: withTiming ? window.__dispatchActTiming?.read() : undefined,
          tracker: window.__dispatchScheduledReads.read(),
        };
      }, timing);
      const tracker = read.tracker;
      timed = read.timed;
      const attributed = attributeActGets(
        recordedGets,
        initial,
        tracker,
        `/api/v1/issues/${start.key}/steps`,
        { allowActOpenedCatchUpGroup: act.allowActOpenedCatchUpGroup }
      );
      await info.attach("act-read-attribution", {
        body: JSON.stringify(
          {
            id: act.id,
            ...tracker,
            recordedGets,
            actCaused: attributed.actCaused,
            actCausedRestarts: attributed.actCausedRestarts,
            independentlyScheduled: attributed.independentlyScheduled,
            unknown: attributed.unknown,
          },
          null,
          2
        ),
        contentType: "application/json",
      });
      expect(
        attributed.actCausedRestarts,
        `${act.title} restarted the history catch-up producer`
      ).toEqual([]);
      expect(
        attributed.unknown,
        `Unattributed GET during ${act.title}: ${JSON.stringify(attributed.unknown)}`
      ).toEqual([]);
      actGets = attributed.actCaused.map(({ path }) => path);
      independentSteps = attributed.independentlyScheduled.length;
    }
    if (timing) {
      const snapshot = timed ?? (await readAct(page));
      const verdict = judgeActTiming(snapshot, 200, {
        allowExtraPaths: [{ path: `/api/v1/issues/${start.key}/steps`, count: independentSteps }],
      });
      await info.attach("act-timing", {
        body: JSON.stringify({ id: act.id, pending, snapshot, verdict }, null, 2),
        contentType: "application/json",
      });
      expect([...actGets].sort()).toEqual([...ready.reads].sort());
      expect(snapshot.input.length, "No trusted input reached the armed control").toBeGreaterThan(
        0
      );
      expect(
        snapshot.content.filter(({ present }) => !present),
        "Required content not drawn"
      ).toEqual([]);
      if (act.unboundedTiming === true) expect(ready.reads).toEqual([]);
      else expect(verdict.errors, JSON.stringify(verdict, null, 2)).toEqual([]);
    }
    if (!timing) expect([...actGets].sort()).toEqual([...ready.reads].sort());
    await ready.after?.();
  } finally {
    release();
    await cpu?.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    await cpu?.detach();
  }
}
