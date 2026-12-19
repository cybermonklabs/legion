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
 *  - an answered ask whose three options are 160 characters each (Done, `/?show=done`, the ask
 *    opened);
 *  - six open asks for the reader with long questions and long options, two of them replied to
 *    by an agent (the Inbox's reply chip), and a mention reply from a session with a long title;
 *  - a project with an 80-character name, the server's cap (the Settings forms' project pickers);
 *  - twelve sessions on the machine `/machines/:machine` opens, each in a tmux window of its own,
 *    the first holding fourteen roles (the machine page's window strip, the Agents page's rows,
 *    its roles list and its chosen agents);
 *  - a live session with a replayed conversation and an uploaded picture, for the two agent
 *    pages the review layers exclude (`agentSession`, `agentArtifactSlug`).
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
import type { LayoutSeed } from "./layout-routes";
import {
  AGED_BY,
  AGED_ISSUE_TITLE,
  AGED_PRIORITY_TITLE,
  AGENT_PICTURE,
  ANSWERS_OPTIONS,
  ANSWERS_QUESTION,
  ANSWERS_TITLE,
  APPROVAL_SPEC,
  APPROVAL_TITLE,
  APPROVAL_VERIFICATION,
  ARCHITECTURE_REPO,
  CHECK_RESULT,
  CHILD_PULLS,
  CHILDREN,
  childTitle,
  excludedLongSession,
  FIRST_CHILD_PLAIN_LINKS,
  INBOX_STRESS_ASKS,
  INBOX_STRESS_OPTIONS,
  INBOX_STRESS_REPLY,
  ISSUE_COMPONENTS,
  inboxStressQuestion,
  inboxStressTitle,
  LIVE_REPLAY_FRAMES,
  longPathCheck,
  MENTION_REPLY,
  mentionBody,
  PARENT_TITLE,
  PLAIN_LINKS,
  PULL_TABLE_QUESTION,
  PULLS,
  PULLS_REPO,
  plainLinks,
  prose,
  SECOND_PRIORITY_TITLE,
  SESSION_GROUP_NAME,
  STRESS_ISSUE_NUMBER,
  STRESS_LABELS,
  STRESS_PROJECT,
  STRESS_ROUTE,
  STRESS_TITLE_OPENING,
  stressGithub,
  stressSessions,
  TABLE_OPTIONS,
} from "./layout-seed-texts";
import { seedReviewRoutes } from "./review-seed";
import { dateIssueBack, setNextIssueNumber } from "./seed";
import { workspaceSessions } from "./workspace-texts";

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
      name: SESSION_GROUP_NAME,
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
 *  a seed replaces every installation, so both repositories are written together. */
async function seedGithub(issue: string): Promise<void> {
  await seedFakeGithub(stressGithub(issue));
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
  await setLiveSessions([...workspaceSessions, ...stressSessions, excludedLongSession]);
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
  const parent = await createIssue({ force: true, project: "CORE", title: PARENT_TITLE });
  const secondPriority = await createPriority({ owner: "alice", title: SECOND_PRIORITY_TITLE });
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
    route: STRESS_ROUTE,
    // The ready locator of `/priorities/:id` matches the title's first words.
    title: prose(STRESS_TITLE_OPENING, 170),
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
      title: childTitle(child),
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
  await recordCheckResult(issue, CHECK_RESULT);

  // A check whose words hold an 80-character path with no space: on production at 400 px a
  // check of this shape made the Verification tab 428 px wide.
  const verification = (await listIssueArtifacts(issue)).find(
    (artifact) => artifact.name === "verification.md"
  );
  if (verification === undefined) {
    throw new Error(`seedLayoutStress: ${issue} has no verification.md to add a check to`);
  }
  await editArtifact(verification.id, {
    ops: [
      {
        after: "block:c-ready",
        markdown: longPathCheck(issue, review.issueArtifactSlug),
        op: "insert",
      },
    ],
  });

  // The Conversation tab: an answered ask whose question holds a table of pull requests wider
  // than a phone's column. An ask's card draws its question whole, where a comment's card draws
  // one line of it until the reader opens the thread.
  const tableOptions = TABLE_OPTIONS.map((label) => ({ label }));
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

  // Done: an answered ask whose three options are 160 characters each, which its opened record
  // draws as the pill of the option chosen.
  const answersIssue = await createIssue({ force: true, project: "CORE", title: ANSWERS_TITLE });
  const options = ANSWERS_OPTIONS.map((label) => ({ label }));
  const answered = await createAsk(
    answersIssue.key,
    { options, question: ANSWERS_QUESTION },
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
  for (let ask = 1; ask <= INBOX_STRESS_ASKS; ask += 1) {
    const askIssue = await createIssue({
      force: true,
      project: "CORE",
      title: inboxStressTitle(ask),
    });
    const asked = await createAsk(
      askIssue.key,
      {
        options: ask % 3 === 0 ? INBOX_STRESS_OPTIONS.map((label) => ({ label })) : undefined,
        question: inboxStressQuestion(ask),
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
          body: INBOX_STRESS_REPLY,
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
    body: mentionBody(replier.title),
    delivery: "btw",
    mentions: [{ target: `session:${replier.session_id}` }],
  });
  await replyToCommentDelivery(
    mention.id,
    { attempt: 1, body: MENTION_REPLY },
    sessionActor(replier).actor
  );

  // The Settings page: a project whose name is 80 characters, the server's cap and production's
  // longest.
  await createProject(STRESS_PROJECT);

  // The agent pages: a replayed conversation and a picture of the live session.
  const live = stressSession(7);
  await publishAgentStreamFrame(
    live.session_id,
    { frames: LIVE_REPLAY_FRAMES, session_id: live.session_id, v: 1 },
    "replay"
  );
  const agentArtifactSlug = await uploadAgentPicture(live.session_id, AGENT_PICTURE);

  // The priorities table's Newest event: a priority second in the order, so the table draws its
  // row at every width, whose one issue last moved `AGED_BY` before the seed ends.
  const aged = await createPriority({ owner: "alice", title: AGED_PRIORITY_TITLE });
  const [firstPriority, nextPriority] = (await listPriorities()).priorities ?? [];
  if (firstPriority === undefined || nextPriority === undefined) {
    throw new Error("seedLayoutStress: the priorities read holds fewer than two priorities");
  }
  await patchPriority(aged.id, { rank: { after: firstPriority.id, before: nextPriority.id } });
  const agedIssue = await createIssue({
    force: true,
    project: review.project,
    title: AGED_ISSUE_TITLE,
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
    spec: APPROVAL_SPEC,
    title: APPROVAL_TITLE,
  });
  await createIssueArtifact(approvalIssue.key, APPROVAL_VERIFICATION);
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
    doneAnswered: answered.id,
    inboxApproval: approvalRequest.ask.id,
    // A clock read, after every write: the rows pin the page clock a minute past it.
    seededAt: new Date().toISOString(),
  };
}
