/** The stress layer's data (`e2e/layout-seed.ts#seedLayoutStress`): its lengths, titles,
 *  questions, sessions, pull requests and architecture source, in a module that loads no
 *  Playwright. The seed writes them, the layout rows' ready locators name some of them
 *  (`e2e/layout-routes.ts`), and the stubbed layout families' entries
 *  (`e2e/stub/answers/inventory/layout-stress.ts`) answer what the server stores of them, so the
 *  value test, which loads those entries without Playwright (plan D1), reads the words the seed
 *  wrote. */
import type { FakeSession } from "./agents";
import { workspaceSessions } from "./workspace-texts";

/** The repository the issue's pull requests and its recorded result stand in. Used by no other
 *  spec: the server remembers which installation covers a repository it has read. */
export const PULLS_REPO = "acme/layout-stress";
/** How many pull requests the issue links, and how many each new child links. A pull request is
 *  linked from one issue at most (`409 EXTERNAL_LINK_TAKEN`), so the children's follow the
 *  issue's: the issue links 1-15 and child `n` links the four after `15 + 4(n-1)`. */
export const PULLS = 15;
export const CHILDREN = 4;
export const CHILD_PULLS = 4;
/** How many links that are no pull request the issue holds, and the first child beside its four
 *  pull requests: each past the rule's cap of ten, so the `links` and `child-links` lists can
 *  break it (R3 of dispatch://INFRA-5200/spec; INFRA-3862 holds 36 links). */
export const PLAIN_LINKS = 12;
export const FIRST_CHILD_PLAIN_LINKS = 8;
/** `count` plain links under one path, so no two issues hold the same address. */
export function plainLinks(owner: string, count: number): { kind: string; url: string }[] {
  return Array.from({ length: count }, (_, index) => ({
    kind: "url",
    url: `https://docs.example.com/dispatch/${owner}/the-layout-rule-and-its-browser-test-${index + 1}`,
  }));
}
/** A pull request's head commit: 40 hex digits, one commit per pull request. */
export const headOf = (pull: number): string => pull.toString(16).padStart(40, "a");

/** The number the first issue this layer writes in CORE takes: four digits, which an issue
 *  key's column must hold at every width. */
export const STRESS_ISSUE_NUMBER = 6216;
/** How long before the seed ends the aged priority's one issue last moved: the rows read a minute
 *  after the seed, so its Newest event reads "13 minutes ago", two digits of minutes. */
export const AGED_BY = "12 minutes";

/** The question of an ask a lane put to its code owner, whose table lists the pull requests that
 *  wait for the owner's review. Its columns' unbroken words - a date, a size, a commit - are
 *  wider together than a phone. */
export const PULL_TABLE_QUESTION = [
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
export const COMPONENTS = [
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
export const ISSUE_COMPONENTS = COMPONENTS.slice(0, 13);

/** Words a production title or question holds, repeated to the length a case needs. */
export function prose(opening: string, length: number): string {
  const filler =
    " - measured on production at every width from 360 to 1920 pixels, where a row of " +
    "elements either scrolls sideways or wraps wherever the width happens to fall";
  let text = opening;
  while (text.length < length) text += filler;
  return text.slice(0, length).trimEnd();
}

/** A session id as Envoy writes one: a UUID, which Dispatch's agent routes require. */
export function stressSessionId(index: number): string {
  return `019a5200-${index.toString(16).padStart(4, "0")}-7a00-8000-${index.toString(16).padStart(12, "0")}`;
}

/** The machine `/machines/:machine` opens: the first workspace session's. */
export const MACHINE = workspaceSessions[0]?.machine_id ?? "";

/** Twelve sessions on that machine, each in a tmux window of its own, with titles of the length
 *  a Legion lane writes. The first holds the claim, the next five subscribe to the issue, the
 *  seventh replies in the Inbox, and the eighth is the live session the agent pages open. The
 *  first also holds thirteen roles no other session holds, fourteen in all, past the cap of ten
 *  a marked `roles` list holds while closed, which the Agents row requires it to mark. The last
 *  sits in a window whose name, with no space in it, is wider than a phone's strip of picks, so
 *  the machine page's pick must end it in an ellipsis inside the strip. */
export const stressSessions: FakeSession[] = Array.from({ length: 12 }, (_, index) => ({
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
 *  list), so the `machines` row draws one machine more over this seed, and no machine page
 *  draws it in a pane. */
export const excludedLongSession: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/legion/INFRA-5200-layout-rule-excluded",
  machine_id: "layout-stress-steer-host",
  roles: [],
  session_id: stressSessionId(13),
  title:
    "Legion reviewer · INFRA-5200 · a session whose title runs long enough to fill the broadcast composer's chip at a tablet width",
};

/** The name of the Delivery session group of eleven stress sessions. It is no session's title,
 *  which the server refuses (`409`). */
export const SESSION_GROUP_NAME = "Layout stress crew";

/** The name of that picture, which its page draws as its heading. */
export const AGENT_PICTURE = "layout-stress-screenshot-of-the-issue-header-at-1280.png";
/** The first words of the live session's reply, which its live view draws once the replay lands. */
export const AGENT_REPLY_OPENING = "The audit is read.";
/** The repository CORE's architecture source is read from. */
export const ARCHITECTURE_REPO = "acme/layout-architecture";
/** The stress issue's title and labels, as `e2e/layout-seed.ts` writes them (its `prose(…, 170)`
 *  title, and these labels): the new issue page's ready locators name them, so a page that drew
 *  another issue, or this one without its stress data, never settles. */
export const STRESS_TITLE =
  "Local testing workflow for Dispatch, with every header property production holds - measured on production at every width from 360 to 1920 pixels, where a row of elements";
export const STRESS_LABELS = [
  "dispatch",
  "layout",
  "issue-header",
  "inbox",
  "accessibility",
  "regression",
  "phone-width",
  "needs-design-review",
  "customer-visible",
  "performance-budget",
  "browser-test",
  "priority-escalation",
  // A label of 40 wide characters with no break, the most the server takes (`maxIssueLabel16`).
  "mw".repeat(20),
];

/** The first words of the stress issue's title, which the seed writes out to 170 characters
 *  (`STRESS_TITLE`): the ready locator of `/priorities/:id` matches them. */
export const STRESS_TITLE_OPENING =
  "Local testing workflow for Dispatch, with every header property production holds";
/** The stress issue's parent. */
export const PARENT_TITLE = "Dispatch's surfaces lay out by one rule, at every width a reader sets";
/** The second priority the stress issue advances. */
export const SECOND_PRIORITY_TITLE =
  "Every surface of Dispatch reads at every width from a phone to a wide screen";
/** The route nobody holds, which the header warns of. */
export const STRESS_ROUTE = "role:layout-stress-reviewer";
/** The title of child `child` of the stress issue, from 1. */
export const childTitle = (child: number): string =>
  prose(`Child ${child}: one surface of the layout rule`, 110);

/** The Verification tab's recorded result, whose run command is one unbroken path of 200
 *  characters. */
export const CHECK_RESULT = {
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
};

/** A check whose words hold an 80-character path with no space: on production at 400 px a check
 *  of this shape made the Verification tab 428 px wide. It serves requirement `r2` of the issue's
 *  requirements document, `slug`. */
export const longPathCheck = (issue: string, slug: string): string =>
  `:::check{#c-long-path serves="dispatch://${issue}/artifact/${slug}#b-r2" surface="cli" run="bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh" negative_control="Point it at a skeleton and it fails."}\n` +
  "Before READY, against production, bash packages/dispatch/e2e/acceptance/converted-verification-check-with-a-long-path.sh\n:::";

/** The options of the answered ask whose question is `PULL_TABLE_QUESTION`; the first is chosen. */
export const TABLE_OPTIONS = [
  "Review #301 first",
  "Review #263 and #284 first",
  "Fold #301, #284 and #276 into one pull request and review that one",
];

/** The Answers page's issue, and its answered ask whose three options are 160 characters each;
 *  the second is chosen. */
export const ANSWERS_TITLE = prose(
  "Which header groups a reader acts on stay on the first line",
  120
);
export const ANSWERS_OPTIONS = ["first", "second", "third"].map((which) =>
  prose(`Keep the ${which} group on the first line and move every other property into Details`, 160)
);
export const ANSWERS_QUESTION = prose(
  "Which group of the issue header stays on its first line at a phone's width?",
  260
);

/** How many open asks the Inbox's stress layer writes, one issue each. */
export const INBOX_STRESS_ASKS = 6;
/** The issue of Inbox stress ask `ask`, from 1. */
export const inboxStressTitle = (ask: number): string =>
  prose(`Inbox stress ${ask}: a question production holds`, 140);
/** The question of Inbox stress ask `ask`. */
export const inboxStressQuestion = (ask: number): string =>
  prose(`Question ${ask}: should the header fold its labels after ten entries`, 420);
/** The two long options of every third Inbox stress ask. */
export const INBOX_STRESS_OPTIONS = [
  prose("Move the claim chip into Details and keep its warning in the header", 150),
  prose("Keep the claim chip in the header and fold the route beside it", 150),
];
/** The agent's reply under the first two Inbox stress asks. */
export const INBOX_STRESS_REPLY = prose(
  "The header still scrolls sideways at 400 pixels on production",
  200
);
/** The reader's mention of the replying session, by its title, and that session's reply. */
export const mentionBody = (title: string): string =>
  `@${title} please re-run the layout test at 360 pixels`;
export const MENTION_REPLY = prose(
  "Re-ran at 360 pixels: the header's rail still scrolls sideways",
  300
);

/** The Settings page's project whose name is 80 characters, the server's cap. */
export const STRESS_PROJECT = {
  key: "STRESS",
  name: prose(
    "Layout stress project whose name is as long as the longest name a deployment holds",
    80
  ),
};

/** The live session's replayed conversation: the reader's turn and the assistant's reply. */
export const LIVE_USER_TEXT = prose("Read the layout audit and fix the issue header", 300);
export const LIVE_ASSISTANT_TEXT = `${AGENT_REPLY_OPENING} The rail lives in packages/dispatch/web/src/features/issue/IssueHeader.tsx/and/its/rail/component/at/one/hundred/and/twenty/characters.tsx\n\n${prose("Next", 600)}`;

/** The aged priority, second in the order, and its one issue. */
export const AGED_PRIORITY_TITLE = prose(
  "Every check of the layout rule reads production's own data",
  110
);
export const AGED_ISSUE_TITLE = prose(
  "The layout test seeds what production holds and the review corpus lacks",
  120
);

/** The approval request's issue: its spec runs to paragraphs, as an approved spec does, and its
 *  Verification document. */
export const APPROVAL_TITLE = prose(
  "The layout rule's spec and its checks, for the reader's approval",
  110
);
export const APPROVAL_SPEC = [
  prose("The layout rule holds on every page a reader opens at a phone's width", 600),
  prose("Every row either wraps its groups whole or shortens the one title it holds", 600),
  prose("Nothing moves for a state the reader cannot see or set", 600),
].join("\n\n");
export const APPROVAL_VERIFICATION = {
  content: "# Verification\n\nThe layout test reads every page at five widths.\n",
  name: "verification.md",
};

/** The live session's replayed conversation, as `publishAgentStreamFrame` takes its frames. */
export const LIVE_REPLAY_FRAMES = [
  {
    kind: "message" as const,
    message: {
      at: 1_000,
      id: "u1000",
      parts: [{ text: LIVE_USER_TEXT, type: "text" as const }],
      role: "user" as const,
      streaming: false,
    },
    seq: 1,
    v: 1 as const,
  },
  {
    kind: "message" as const,
    message: {
      at: 2_000,
      id: "a2000",
      parts: [{ text: LIVE_ASSISTANT_TEXT, type: "text" as const }],
      role: "assistant" as const,
      streaming: false,
    },
    seq: 2,
    v: 1 as const,
  },
];

/** The fake GitHub's one seed of the stress layer (`seedFakeGithub`): the issue's pull requests
 *  and their checks, and the architecture model. A seed replaces every installation, so both
 *  repositories are written together. Every third pull request has a failing check, so the header
 *  draws both states. */
export function stressGithub(issue: string) {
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
  return {
    [ARCHITECTURE_REPO]: { contents: "read", files, installation_id: 5201 },
    [PULLS_REPO]: {
      check_runs: checkRuns,
      commit_pulls: { [headOf(1)]: [1] },
      contents: "read",
      installation_id: 5202,
      pull_requests: "read",
      pulls,
    },
  };
}
