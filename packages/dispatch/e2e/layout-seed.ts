/** The stress layer the layout rows read every page through (`e2e/layout-rule.stub.e2e.ts`):
 *  `e2e/review-seed.ts`'s corpus, and on top of it the data the layout
 *  defects of dispatch://INFRA-5200 need to show. The review corpus is small on purpose - a visual
 *  baseline reads it - so a row of chips that scrolls sideways at forty entries draws three there
 *  and passes; this layer writes the lengths production holds, so a page that breaks the layout
 *  rule on production breaks it here.
 *
 *  It changes nothing `seedReviewRoutes` writes that a route's readiness reads: the issue the
 *  issue routes open keeps its spec, documents and asks, and its new title still begins with the
 *  words the priority page's ready locator matches (`e2e/review-routes.ts`).
 *
 *  What it adds, each for the defect the INFRA-5200 audit measured on production
 *  (dispatch://INFRA-5200/spec, "Problem"):
 *  - on the issue the issue routes open: a 170-character title, thirteen labels (one of them 40
 *    characters with no break), a `role:` route
 *    nobody holds, a claim by a session with a 64-character title, a parent, two priorities,
 *    fifteen GitHub pull requests with checks, twelve links that are no pull request, five
 *    subscribers, thirteen components of a fifteen-component architecture source, four more
 *    children of four pull requests each (the first with eight plain links beside them, twelve
 *    links in all), a recorded result whose run command is 200 characters with no space, and a
 *    check whose words hold an 80-character path (the header, its state row, the Children tab,
 *    the Verification tab), and an answered ask whose question holds a markdown table wider
 *    than a phone (the Conversation and Decisions tabs);
 *  - four-digit keys on every issue this layer writes in CORE (the Key column of the issues
 *    tables);
 *  - a priority placed second in the order whose one issue last moved twelve minutes before the
 *    seed, so its Newest event reads two digits of minutes (the priorities table);
 *  - an open approval request over an issue's spec and its Verification document, for the
 *    reader (the Inbox's reading view of an approval, whose state names both documents);
 *  - an answered ask whose three options are 160 characters each (`/answers`);
 *  - six open asks for the reader with long questions and long options, two of them replied to
 *    by an agent (the Inbox's reply chip), and a mention reply from a session with a long title;
 *  - a project with an 80-character name, the server's cap (the Settings forms' project pickers);
 *  - twelve sessions on the machine `/machines/:machine` opens, each in a tmux window of its own,
 *    the first holding fourteen roles (the machine page's window strip, the Agents page's rows,
 *    its roles list and its chosen agents);
 *  - a live session with a replayed conversation and an uploaded picture, for the two agent
 *    pages the review layers exclude (`agentSession`, `agentArtifactSlug`);
 *  - a conversation comment for the new page's open thread and, if needed, a reference to hover.
 *
 *  Every write goes through `e2e/api.ts`, as `e2e/workspace.ts` writes: a person's as alice, a
 *  session's under the agent bearer with the session's title stamped in `origin`. Two writes take
 *  no input from the API and go through `e2e/seed.ts`'s helpers: CORE's issue counter
 *  (`setNextIssueNumber`), and the aged issue's times (`dateIssueBack`), which move its events'
 *  `created_at` and the issue row's `created_at`, `updated_at` and `last_event_at`. The fakes are
 *  seeded as the suite seeds them elsewhere: the fake GitHub's repositories
 *  (`e2e/fake-github-helpers.ts`), the fake Envoy's sessions and interests (`e2e/agents.ts`). */

import { expect } from "@playwright/test";
import type { Actor } from "../web/src/api/types";

import { type FakeSession, setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  editArtifact,
  getIssue,
  listComments,
  listIssueArtifacts,
  listPriorities,
  patchIssue,
  patchPriority,
  publishAgentStreamFrame,
  putArchitectureSource,
  recordCheckResult,
  replyToCommentDelivery,
  requestApproval,
  syncArchitectureSource,
  uploadAgentPicture,
  userHeaders,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { STRESS_LABELS, WHOLE_TEXT } from "./layout-issue-routes";
import {
  AGENT_PICTURE,
  AGENT_REPLY_OPENING,
  ARCHITECTURE_REPO,
  type LayoutSeed,
} from "./layout-routes";
import { seedReviewRoutes } from "./review-seed";
import { dateIssueBack, setNextIssueNumber } from "./seed";
import { workspaceSessions } from "./workspace";

/** The repository the issue's pull requests and its recorded result stand in. Used by no other
 *  spec: the server remembers which installation covers a repository it has read. */
const PULLS_REPO = "acme/layout-stress";
/** How many pull requests the issue links, and how many each new child links. A pull request is
 *  linked from one issue at most (`409 EXTERNAL_LINK_TAKEN`), so the children's follow the
 *  issue's: the issue links 1-15 and child `n` links the four after `15 + 4(n-1)`. */
const PULLS = 15;
const CHILDREN = 4;
const CHILD_PULLS = 4;
/** How many links that are no pull request the issue holds, and the first child beside its four
 *  pull requests: each past the rule's cap of ten, so the `links` and `child-links` lists can
 *  break it (R3 of dispatch://INFRA-5200/spec; INFRA-3862 holds 36 links). */
const PLAIN_LINKS = 12;
const FIRST_CHILD_PLAIN_LINKS = 8;
/** `count` plain links under one path, so no two issues hold the same address. */
function plainLinks(owner: string, count: number): { kind: string; url: string }[] {
  return Array.from({ length: count }, (_, index) => ({
    kind: "url",
    url: `https://docs.example.com/dispatch/${owner}/the-layout-rule-and-its-browser-test-${index + 1}`,
  }));
}
/** A pull request's head commit: 40 hex digits, one commit per pull request. */
const headOf = (pull: number): string => pull.toString(16).padStart(40, "a");

/** The number the first issue this layer writes in CORE takes: four digits, which an issue
 *  key's column must hold at every width. */
const STRESS_ISSUE_NUMBER = 6216;
/** How long before the seed ends the aged priority's one issue last moved: the rows read a minute
 *  after the seed, so its Newest event reads "13 minutes ago", two digits of minutes. */
const AGED_BY = "12 minutes";

/** The question of an ask a lane put to its code owner, whose table lists the pull requests that
 *  wait for the owner's review. Its columns' unbroken words - a date, a size, a commit - are
 *  wider together than a phone. */
const PULL_TABLE_QUESTION = [
  "Which pull request on acme/layout-stress do you review first as code owner?",
  "",
  "Five pull requests there change a page's layout, and each waits for your review on GitHub. Your rule is that one such pull request is open at a time.",
  "",
  "| PR | Change | Size | Opened | State |",
  "|---|---|---|---|---|",
  "| #301 | issue header: a claim chip that cannot fit moves to the next line whole, and its warning stays in the header | +27/−14, 10 files | 2026-11-19 | side reviewer approved 5c2e07d1 |",
  "| #263 | inbox: the reading pane keeps its width when an option is 160 characters | +1/−1, 1 file | 2026-11-09 | not reviewed |",
  "| #284 | settings: a project name of 80 characters wraps inside its picker | +6/−2, 3 files | 2026-11-17 | not reviewed |",
  "| #276 | agents: the roles list shows ten roles and then +N | +31/−8, 3 files | 2026-11-15 | not reviewed |",
  "| #298 | the layout test reads every page at five widths, a new browser layer | +139,412/−581, 417 files | 2026-11-19 | not reviewed |",
].join("\n");

/** The fifteen components of the architecture source, by the file each is read from; the issue
 *  names the first thirteen. */
const COMPONENTS = [
  "issue-header",
  "issue-tabs",
  "inbox-list",
  "inbox-reading-pane",
  "answers-page",
  "settings-forms",
  "agent-live-view",
  "machine-page",
  "agents-page",
  "project-issues-table",
  "priorities-table",
  "sidebar-navigation",
  "verification-tab",
  "children-tab",
  "artifacts-tab",
];
const ISSUE_COMPONENTS = COMPONENTS.slice(0, 13);

/** Words a production title or question holds, repeated to the length a case needs. */
function prose(opening: string, length: number): string {
  const filler =
    " - measured on production at every width from 360 to 1920 pixels, where a row of " +
    "elements either scrolls sideways or wraps wherever the width happens to fall";
  let text = opening;
  while (text.length < length) text += filler;
  return text.slice(0, length).trimEnd();
}

/** A session id as Envoy writes one: a UUID, which Dispatch's agent routes require. */
function stressSessionId(index: number): string {
  return `019a5200-${index.toString(16).padStart(4, "0")}-7a00-8000-${index.toString(16).padStart(12, "0")}`;
}

/** The machine `/machines/:machine` opens: the first workspace session's. */
const MACHINE = workspaceSessions[0]?.machine_id ?? "";

/** Twelve sessions on that machine, each in a tmux window of its own, with titles of the length
 *  a Legion lane writes. The first holds the claim, the next five subscribe to the issue, the
 *  seventh replies in the Inbox, and the eighth is the live session the agent pages open. The
 *  first also holds thirteen roles no other session holds, fourteen in all, past the cap of ten
 *  a marked `roles` list holds while closed, which the Agents row requires it to mark. The last
 *  sits in a window whose name, with no space in it, is wider than a phone's strip of picks, so
 *  the machine page's pick must end it in an ellipsis inside the strip. */
const stressSessions: FakeSession[] = Array.from({ length: 12 }, (_, index) => ({
  capabilities: ["aside", "btw", "steer"],
  dir: `/workspaces/legion/INFRA-5200-layout-rule-worktree-${index + 1}`,
  machine_id: MACHINE,
  roles: [
    `legion-architect-core-${index + 1}`,
    ...(index === 0
      ? Array.from({ length: 13 }, (_, role) => `legion-layout-stress-${role + 1}`)
      : []),
  ],
  session_id: stressSessionId(index + 1),
  title:
    index === 0
      ? "Legion implementer · INFRA-5200 · the layout rule's browser test"
      : `Legion architect · INFRA-${5200 + index} · Dispatch layout rule and its stress seed`,
  tmux_place: {
    layout: `b262,80x24,0,0,${index}`,
    pane_id: `%${index}`,
    pane_index: 0,
    server_pid: "5200",
    session_name: "legion",
    socket: "/tmp/tmux-1000/default",
    window_id: `@${index + 1}`,
    window_index: index + 1,
    window_name:
      index === 11
        ? "infra-5211-layout-rule-lane-with-a-window-name-wider-than-a-phone-strip-of-picks"
        : `infra-${5200 + index}-layout-rule-lane`,
    zoomed: false,
  },
}));

/** A session that takes only Steer, which no broadcast defaults to, so selecting every agent
 *  excludes it, and whose title is as long as a lane's gets: the composer's chip for it carries
 *  the title and the reason it is left out, which must wrap or shrink inside the composer at
 *  every width rather than scroll it sideways. It runs on a machine of its own, in no pane:
 *  `/machines` lists that machine (`machines/MachinesPage.tsx` lists every host of the agent
 *  list), so a re-recorded `machines` row draws one machine more, and no machine page draws it
 *  in a pane. */
const excludedLongSession: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/legion/INFRA-5200-layout-rule-excluded",
  machine_id: "layout-stress-steer-host",
  roles: [],
  session_id: stressSessionId(13),
  title:
    "Legion reviewer · INFRA-5200 · a session whose title runs long enough to fill the broadcast composer's chip at a tablet width",
};

function sessionActor(session: FakeSession): { actor: Actor; as: "agent" } {
  return {
    actor: { id: session.session_id, kind: "session", origin: { session_title: session.title } },
    as: "agent",
  };
}

function stressSession(index: number): FakeSession {
  const session = stressSessions[index];
  if (session === undefined) throw new Error(`seedLayoutStress: no stress session ${index}`);
  return session;
}

/** A Delivery session group of eleven stress sessions, created as alice, so the session-groups
 *  editor draws a group's chips past their cap of ten. Its name is no session's title, which the
 *  server refuses (`409`). */
async function seedSessionGroup(): Promise<void> {
  const response = await fetch(new URL("/api/v1/delivery/session-groups", baseUrl), {
    body: JSON.stringify({
      name: "Layout stress crew",
      sessions: stressSessions.slice(0, 11).map((session) => session.session_id),
    }),
    headers: {
      ...(await userHeaders("alice")),
      "Content-Type": "application/json",
      "Idempotency-Key": crypto.randomUUID(),
    },
    method: "POST",
  });
  if (!response.ok) {
    throw new Error(`session group: ${response.status} ${await response.text()}`);
  }
}
/** The pull requests, their checks and the architecture model, in the fake GitHub's one seed:
 *  a seed replaces every installation, so both repositories are written together. Every third
 *  pull request has a failing check, so the header draws both states. */
async function seedGithub(issue: string): Promise<void> {
  const pulls: Record<string, { head_sha: string; state: string; title: string }> = {};
  const checkRuns: Record<
    string,
    { check_suite_id: number; conclusion: string; id: number; name: string; status: string }[]
  > = {};
  for (let pull = 1; pull <= PULLS + CHILDREN * CHILD_PULLS; pull += 1) {
    pulls[String(pull)] = {
      head_sha: headOf(pull),
      state: pull % 5 === 0 ? "closed" : "open",
      title: prose(`${issue} part ${pull}: the layout rule on one more surface`, 90),
    };
    checkRuns[headOf(pull)] = [
      {
        check_suite_id: pull * 10,
        conclusion: "success",
        id: pull * 10,
        name: "lint",
        status: "completed",
      },
      {
        check_suite_id: pull * 10 + 1,
        conclusion: pull % 3 === 0 ? "failure" : "success",
        id: pull * 10 + 1,
        name: "dispatch-browser",
        status: "completed",
      },
    ];
  }
  const files = Object.fromEntries(
    COMPONENTS.map((id) => [
      `${id}.md`,
      `---\ntitle: ${prose(`The ${id.replaceAll("-", " ")}`, 48)}\n---\nOne part of the dashboard.\n`,
    ])
  );
  await seedFakeGithub({
    [ARCHITECTURE_REPO]: { contents: "read", files, installation_id: 5201 },
    [PULLS_REPO]: {
      check_runs: checkRuns,
      commit_pulls: { [headOf(1)]: [1] },
      contents: "read",
      installation_id: 5202,
      pull_requests: "read",
      pulls,
    },
  });
}

/** Seeds the review corpus and the stress layer on top of it into an empty database; the caller
 *  resets first. `boundMs` is the bound of the review corpus's own waits (`seedReviewRoutes`). */
export async function seedLayoutStress({
  boundMs,
}: {
  readonly boundMs: number;
}): Promise<LayoutSeed> {
  const review = await seedReviewRoutes({ boundMs });
  const issue = review.issue;
  // Every session the rows draw is seen once, now. A session seeded with no `last_seen` is "live
  // now" on every read (`fake-envoy.ts`'s `asSeen`), but the rows pin the page's date a minute
  // past the seed (`seededAt`), so its "seen" text would move with the real time between the seed
  // and each load, and two loads of one pair could draw "seen just now" and "seen in 1 minute".
  const seenAt = Date.now();
  await setLiveSessions(
    [...workspaceSessions, ...stressSessions, excludedLongSession].map((session) => ({
      ...session,
      last_seen: session.last_seen ?? seenAt,
    }))
  );
  await seedSessionGroup();
  await seedGithub(issue);
  await putArchitectureSource("CORE", { branch: "main", repo: ARCHITECTURE_REPO });
  const source = await syncArchitectureSource("CORE", ARCHITECTURE_REPO);
  if (source.last_error !== null) {
    throw new Error(
      `seedLayoutStress: the architecture source did not import: ${source.last_error}`
    );
  }

  // Every issue this layer writes in CORE from here on takes a four-digit number.
  await setNextIssueNumber(review.project, STRESS_ISSUE_NUMBER);

  // The issue's header: every property production's longest headers hold.
  const parent = await createIssue({
    force: true,
    project: "CORE",
    title: "Dispatch's surfaces lay out by one rule, at every width a reader sets",
  });
  const secondPriority = await createPriority({
    owner: "alice",
    title: "Every surface of Dispatch reads at every width from a phone to a wide screen",
  });
  const pullUrl = (pull: number) => `https://github.com/${PULLS_REPO}/pull/${pull}`;
  await patchIssue(issue, {
    advances: [review.priority, secondPriority.id],
    components: { ids: ISSUE_COMPONENTS, mode: "explicit" },
    external_links: [
      ...Array.from({ length: PULLS }, (_, index) => ({
        kind: "github_pr",
        url: pullUrl(index + 1),
      })),
      // Links that are no pull request, which today's header draws beside them and the
      // redrawn Details lists apart (`links`): more than the rule's cap.
      ...plainLinks("stress-issue", PLAIN_LINKS),
    ],
    labels: [...STRESS_LABELS],
    parent: parent.key,
    repo: PULLS_REPO,
    route: "role:layout-stress-reviewer",
    // The ready locator of `/priorities/:id` matches the title's first words.
    title: prose(
      "Local testing workflow for Dispatch, with every header property production holds",
      170
    ),
  });
  await claimIssue(issue, sessionActor(stressSession(0)));
  await setInterests(
    stressSessions.slice(1, 6).map((session) => ({
      session_id: session.session_id,
      topics: [`notifications.dispatch.issue.${issue}.>`],
    }))
  );
  // One after the other, so the Children tab lists them in one order on every run.
  for (let child = 1; child <= CHILDREN; child += 1) {
    const created = await createIssue({
      force: true,
      parent: issue,
      project: "CORE",
      title: prose(`Child ${child}: one surface of the layout rule`, 110),
    });
    await patchIssue(created.key, {
      external_links: [
        ...Array.from({ length: CHILD_PULLS }, (_, index) => ({
          kind: "github_pr",
          url: pullUrl(PULLS + (child - 1) * CHILD_PULLS + index + 1),
        })),
        // The first child's links run past the cap of its `child-links` list.
        ...plainLinks(`child-${child}`, child === 1 ? FIRST_CHILD_PLAIN_LINKS : 0),
      ],
      status: child % 2 === 0 ? "in_progress" : "todo",
    });
  }
  // The Verification tab's run command: one unbroken path of 200 characters.
  await recordCheckResult(issue, {
    check: "c-routes",
    commit: headOf(1),
    negative_control: "Dropped a row of the route table and the test named the route it lost.",
    observed: "every route of the router reviewed or excluded",
    role: "tester",
    run: `packages/dispatch/e2e/__tests__/review-routes.test.ts::${"covers-every-route-of-the-router-reviewed-or-excluded-with-a-reason/".repeat(3)}`.slice(
      0,
      200
    ),
    surface: "cli",
    verdict: "pass",
  });

  // A check whose words hold an 80-character path with no space: on production at 400 px a
  // check of this shape made the Verification tab 428 px wide.
  const verification = (await listIssueArtifacts(issue)).find(
    (artifact) => artifact.name === "verification.md"
  );
  if (verification === undefined) {
    throw new Error(`seedLayoutStress: ${issue} has no verification.md to add a check to`);
  }
  // Whole-text nodes belong in the primary spec, which the actual Conversation and Verification
  // tree reads.
  const primary = (await getIssue(issue)).artifacts?.find((artifact) => artifact.primary);
  if (primary === undefined) throw new Error("The whole-text fixture has no primary spec");
  await editArtifact(
    primary.id,
    {
      ops: [
        {
          after: "end",
          op: "insert",
          markdown: `:::requirement{#r-layout-text}\n${WHOLE_TEXT}\n:::\n\n:::decision{#d-layout-text shaped="dispatch://${issue}/spec#b-r-layout-text"}\n${WHOLE_TEXT}\n:::\n`,
        },
      ],
    },
    sessionActor(stressSession(0))
  );
  // The recording seed makes these writes; browser readers only open controls and type drafts.
  // The two threads the preservation route reads stand on the Verification document's two checks:
  // the outline draws blocks only of the primary spec, the plan and the Verification document
  // (`useIssueTree.ts`'s `treeDocumentIds`), and the new page draws a document only for a block
  // row a reader edits (`StagedDocument`), so a thread on any other document has no row to open.
  // That document is not the primary spec, so opening it sends no read mark (`useSpecMarks`).
  const documentComment = await createComment(issue, {
    anchor: { artifact: verification.slug, quote: "Every route of the router is reviewed" },
    body: "Keep this anchored thread and its Reply control beside the document.",
  });
  const documentCommentOther = await createComment(
    issue,
    {
      anchor: { artifact: verification.slug, quote: "Each page is read once it is drawn" },
      body: "Keep the second anchored thread mounted through every sidebar disclosure.",
    },
    { login: "bob" }
  );
  const documentMark = documentComment.anchor?.mark_id;
  if (typeof documentMark !== "string" || documentMark === "")
    throw new Error("The real document comment has no persisted anchor mark");
  // The claim holder's edit opens no delayed human-edit notice between paired loads.
  await editArtifact(
    verification.id,
    {
      ops: [
        {
          after: "block:c-ready",
          markdown:
            `:::check{#c-long-path serves="dispatch://${issue}/artifact/${review.issueArtifactSlug}#b-r2 dispatch://${issue}/spec#b-r-layout-text" surface="cli" run="bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh" negative_control="Point it at a skeleton and it fails."}\n` +
            `Before READY, against production, bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh\n\n${WHOLE_TEXT}\n:::`,
          op: "insert",
        },
      ],
    },
    sessionActor(stressSession(0))
  );

  // The Conversation tab: an answered ask whose question holds a table of pull requests wider
  // than a phone's column. An ask's card draws its question whole, where a comment's card draws
  // one line of it until the reader opens the thread.
  const tableOptions = [
    "Review #301 first",
    "Review #263 and #284 first",
    "Fold #301, #284 and #276 into one pull request and review that one",
  ].map((label) => ({ label }));
  const tableAsk = await createAsk(
    issue,
    { options: tableOptions, question: PULL_TABLE_QUESTION, urgency: "low" },
    sessionActor(stressSession(2))
  );
  await answerAsk(
    tableAsk.id,
    { expected_edited_at: null, selected: [tableOptions[0]?.label ?? ""] },
    { login: "alice" }
  );

  // The Answers page: an answered ask whose three options are 160 characters each.
  const answersIssue = await createIssue({
    force: true,
    project: "CORE",
    title: prose("Which header groups a reader acts on stay on the first line", 120),
  });
  const options = ["first", "second", "third"].map((which) => ({
    label: prose(
      `Keep the ${which} group on the first line and move every other property into Details`,
      160
    ),
  }));
  const answered = await createAsk(
    answersIssue.key,
    {
      options,
      question: prose(
        "Which group of the issue header stays on its first line at a phone's width?",
        260
      ),
    },
    sessionActor(stressSession(1))
  );
  await answerAsk(
    answered.id,
    { expected_edited_at: null, selected: [options[1]?.label ?? ""] },
    { login: "alice" }
  );

  // The Inbox: six open asks for alice with long questions, two with long options, and a reply
  // from a session with a long title. Low and medium urgency, so the blocking ask the review
  // corpus writes stays the row the reading pane opens on.
  for (let ask = 1; ask <= 6; ask += 1) {
    const askIssue = await createIssue({
      force: true,
      project: "CORE",
      title: prose(`Inbox stress ${ask}: a question production holds`, 140),
    });
    const asked = await createAsk(
      askIssue.key,
      {
        options:
          ask % 3 === 0
            ? [
                {
                  label: prose(
                    "Move the claim chip into Details and keep its warning in the header",
                    150
                  ),
                },
                {
                  label: prose(
                    "Keep the claim chip in the header and fold the route beside it",
                    150
                  ),
                },
              ]
            : undefined,
        question: prose(
          `Question ${ask}: should the header fold its labels after ten entries`,
          420
        ),
        urgency: ask % 2 === 0 ? "med" : "low",
      },
      sessionActor(stressSession(ask))
    );
    // The Inbox row's reply chip ("<agent> replied", `InboxRowChip` in `features/inbox/Inbox.tsx`):
    // an agent's reply under the ask, which hands the turn back to the reader, as
    // `dispatch comment --reply-to-ask` writes it (`ask_id`, `envoy-client`'s conversation tool).
    // From the session with the 64-character title, on the first two asks.
    if (ask <= 2) {
      await createComment(
        askIssue.key,
        {
          ask_id: asked.id,
          body: prose("The header still scrolls sideways at 400 pixels on production", 200),
          turn: "human",
        },
        sessionActor(stressSession(0))
      );
    }
  }
  // On an issue with no priority, so the reply's row lists under the Inbox's last band and the
  // spec decision the review corpus writes stays the row the reading pane opens on (the inbox
  // route's ready locator, `e2e/review-routes.ts`).
  const replier = stressSession(6);
  const mention = await createComment(answersIssue.key, {
    body: `@${replier.title} please re-run the layout test at 360 pixels`,
    delivery: "btw",
    mentions: [{ target: `session:${replier.session_id}` }],
  });
  await replyToCommentDelivery(
    mention.id,
    {
      attempt: 1,
      body: prose("Re-ran at 360 pixels: the header's rail still scrolls sideways", 300),
    },
    sessionActor(replier).actor
  );

  // The Settings page: a project whose name is 80 characters, the server's cap and production's
  // longest.
  await createProject({
    key: "STRESS",
    name: prose(
      "Layout stress project whose name is as long as the longest name a deployment holds",
      80
    ),
  });

  // The agent pages: a replayed conversation and a picture of the live session.
  const live = stressSession(7);
  await publishAgentStreamFrame(
    live.session_id,
    {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "u1000",
            parts: [
              { text: prose("Read the layout audit and fix the issue header", 300), type: "text" },
            ],
            role: "user",
            streaming: false,
          },
          seq: 1,
          v: 1,
        },
        {
          kind: "message",
          message: {
            at: 2_000,
            id: "a2000",
            parts: [
              {
                text: `${AGENT_REPLY_OPENING} The rail lives in packages/dispatch/web/src/features/issue/IssueHeader.tsx/and/its/rail/component/at/one/hundred/and/twenty/characters.tsx\n\n${prose("Next", 600)}`,
                type: "text",
              },
            ],
            role: "assistant",
            streaming: false,
          },
          seq: 2,
          v: 1,
        },
      ],
      session_id: live.session_id,
      v: 1,
    },
    "replay"
  );
  const agentArtifactSlug = await uploadAgentPicture(live.session_id, AGENT_PICTURE);

  // The review corpus already seeds both Pipeline tables. Its workflow issue has no
  // conversation comment with a reference, so give Conversation and Threads a root to read.
  const comments = await listComments(issue);
  const hasReference = comments.some((comment) => comment.body?.includes("dispatch://"));
  const thread = await createComment(issue, {
    body: hasReference
      ? "The layout audit reads this thread."
      : `The layout audit reads dispatch://${parent.key} beside this issue.`,
  });

  // The priorities table's Newest event: a priority second in the order, so the table draws its
  // row at every width, whose one issue last moved `AGED_BY` before the seed ends.
  const aged = await createPriority({
    owner: "alice",
    title: prose("Every check of the layout rule reads production's own data", 110),
  });
  const [firstPriority, nextPriority] = (await listPriorities()).priorities ?? [];
  if (firstPriority === undefined || nextPriority === undefined) {
    throw new Error("seedLayoutStress: the priorities read holds fewer than two priorities");
  }
  await patchPriority(aged.id, { rank: { after: firstPriority.id, before: nextPriority.id } });
  const agedIssue = await createIssue({
    force: true,
    project: review.project,
    title: prose("The layout test seeds what production holds and the review corpus lacks", 120),
  });
  await patchIssue(agedIssue.key, { advances: [aged.id], status: "in_progress" });
  await dateIssueBack(agedIssue.key, AGED_BY);

  // The Inbox's reading view of an approval: one request over an issue's spec and its
  // Verification document, whose state names both ("Awaiting approval of spec.md v1 and
  // verification.md v1"). On an issue of its own with no priority, so its row lists under the
  // Inbox's last band and the review corpus's blocking ask stays the row the wide layout opens on.
  // The spec runs to paragraphs, as an approved spec does, so the document under the question
  // takes more lines in a narrower column: a resize of the open request changes its height.
  const approvalIssue = await createIssue({
    force: true,
    project: review.project,
    spec: [
      prose("The layout rule holds on every page a reader opens at a phone's width", 600),
      prose("Every row either wraps its groups whole or shortens the one title it holds", 600),
      prose("Nothing moves for a state the reader cannot see or set", 600),
    ].join("\n\n"),
    title: prose("The layout rule's spec and its checks, for the reader's approval", 110),
  });
  await createIssueArtifact(approvalIssue.key, {
    content: "# Verification\n\nThe layout test reads every page at five widths.\n",
    name: "verification.md",
  });
  const approvalRequest = await requestApproval(
    approvalIssue.primary_artifact_id,
    { include_verification: true },
    sessionActor(stressSession(4))
  );
  if (approvalRequest.ask === null) {
    throw new Error(`seedLayoutStress: the approval request on ${approvalIssue.key} opened no ask`);
  }

  // The route nobody holds is drawn as a warning only once Dispatch has judged it `no_holder`
  // against the listener's session list, which it re-reads every few seconds: before that it
  // answers `unknown` and every page draws no warning. A page read in that gap drew the warning on
  // one run and not on the next, so the seed is done only once the verdict stands.
  await expect
    .poll(async () => (await getIssue(issue)).route_status, {
      message: `${issue}'s route reads no_holder`,
      timeout: boundMs,
    })
    .toBe("no_holder");

  return {
    ...review,
    agentArtifactSlug,
    agentSession: live.session_id,
    inboxApproval: approvalRequest.ask.id,
    issueThread: thread.id,
    documentComment: documentComment.id,
    documentCommentOther: documentCommentOther.id,
    documentMark,
    // The editable row is the check the first thread's quote stands in (`review-seed.ts`'s
    // verification.md), not the anchor's block, which names the check's inner paragraph.
    documentCommentNode: `${verification.slug}#b-c-routes`,
    wholeTextStatement: `${primary.slug}#b-r-layout-text`,
    wholeTextDecision: `${primary.slug}#b-d-layout-text`,
    // A clock read, after every write: the rows pin the page clock a minute past it.
    seededAt: new Date().toISOString(),
  };
}
