/** @stack real two Dispatch processes serve two builds of the web app behind the round-robin proxy,
 *  and every route's page is opened from one process with its assets fetched from the other */
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { isAbsolute, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import type { DatadogRum } from "@datadog/browser-rum-slim";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";

import { markdownWorkerThreshold } from "../web/src/features/refs/markdown-worker-threshold";
import { type AnswerAgentStream, agentStreamTest } from "./agent-stream-test";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  e2eAgentToken,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
  uploadAgentPicture,
  uploadIssueFile,
  userHeaders,
} from "./api";
import { measureBrowserLoad } from "./browser-consumption";
import { issueCheckIn, moveCheckInClock, recordReminder, turnOnCheckIn } from "./check-ins";
import { codeSamples } from "./code-samples";
import { seedDeliverySettings } from "./delivery-seed";
import { connectedDot, documentEditor } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { setModelRules } from "./fake-model-helpers";
import { controlRow } from "./filters";
import {
  binaryB,
  type DispatchProcess,
  pinnedTo,
  processPinCookie,
  processPinHeader,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import { inboxPane, inboxRow, openCardMore, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { restoreProcesses, startProcess, stopProcess } from "./process-control";
import { sql } from "./psql";
import { commentField, refPicker } from "./ref-picker";
import type { ProxiedRequest } from "./round-robin-proxy";
import { liveWindowSeconds } from "./seed";
import { navigateInApp } from "./sends";
import { recordTabReloads, tabReloads } from "./shell";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Request,
  test,
} from "./test";
import { PNG_RED } from "./tiny-pictures";
import {
  type ExcusedVisit,
  excusedLines,
  excusedVisit,
  filesReachedBy,
  refusalsOf,
  uncaughtBeside,
  unlessEnded,
  type VisitReads,
  type WatchedReads,
  watchReads,
} from "./two-builds-answers";
import {
  type Dist,
  distCommit,
  lazyFiles,
  type PairVerdict,
  pairVerdict,
  readDist,
} from "./two-builds-pair";
import { type LazyPiece, lazyPieces, type WalkRoutePath, walkRoutes } from "./two-builds-routes";
import { signIn } from "./users";
import { testTone } from "./wav-fixture";

const webDists: Record<DispatchProcess, string> = { a: webDistOf("a"), b: webDistOf("b") };

interface GivenPair {
  readonly dists: Record<DispatchProcess, Dist>;
  readonly verdict: PairVerdict;
  readonly line: string;
}

let given: GivenPair;

function witnessCount(direction: string, witnesses: readonly string[]): string {
  return `${direction} witnesses ${witnesses.length} (${witnesses[0] ?? "none"})`;
}

const unreachable: readonly { readonly file: RegExp; readonly reason: string }[] = [];

test.beforeAll(() => {
  const dists: Record<DispatchProcess, Dist> = {
    a: readDist(webDists.a),
    b: readDist(webDists.b),
  };
  const verdict = pairVerdict(dists.a, dists.b);
  const line =
    verdict.verdict === "one build"
      ? "one build: B's web dist equals A's"
      : `two builds: A ${dists.a.entry} (this tree), B ${dists.b.entry} ` +
        `(${distCommit(webDists.b) ?? "provenance unknown"}); ` +
        `${witnessCount("A→B", verdict.aToB)}, ${witnessCount("B→A", verdict.bToA)}`;
  given = { dists, line, verdict };
  test.info().annotations.push({ description: line, type: "the given pair" });
  console.log(line);
});

test.beforeEach(async () => {
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
});

const machine = "two-builds-host";

const windowLayout = "b05b,80x24,0,0[80x12,0,0,0,80x11,0,13{40x11,0,13,1,39x11,41,13,2}]";

const session: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/two-builds",
  machine_id: machine,
  roles: ["planner"],
  session_id: "019a2b3c-0559-7000-8000-000000000559",
  title: "Two builds planner",
  tmux_place: {
    layout: windowLayout,
    pane_id: "%0",
    pane_index: 0,
    server_pid: "4242",
    session_name: "main",
    socket: "/tmp/tmux-1000/default",
    window_id: "@1",
    window_index: 1,
    window_name: "agents",
    zoomed: false,
  },
};

const shown = {
  agentReply: "The release notes are read.",
  answer: "Both builds serve the rollout.",
  child: "Split the rollout",
  comment: "The rollout waits on the canary.",
  document: "The handbook explains the rollout.",
  issue: "Roll out two builds",
  issueArtifact: "These notes track the rollout.",
  picture: "The rollout page as I see it.",
  spec: "Both builds serve every page.",
  treeIssue: "Draw both builds in one outline",
  treePost: "Each build draws the outline the other build wrote.",
  treeRequirement: "Every row of the outline loads from either build.",
};

const handbookTable = [
  "| Step | Build |",
  "| --- | --- |",
  "| Serve the assets | B |",
  "| Draw the page | A |",
].join("\n");

const longListItems = 300;
const longList = "- a rollout step\n".repeat(longListItems);

const agentReplyNote = "- a release note\n";
const agentReplyNotes = Math.ceil(markdownWorkerThreshold / agentReplyNote.length) + 50;
const agentReply = `${shown.agentReply}\n\n${agentReplyNote.repeat(agentReplyNotes)}`;

const diagram = { from: "Canary", to: "Rollout" };

const askedInBar = "two builds";

const messageAuthor = {
  actor: { id: "e2e-two-builds-agent", kind: "session" as const },
  as: "agent" as const,
};

interface Seeded {
  readonly agentArtifact: string;
  readonly broadcast: string;
  readonly document: string;
  readonly inheritedAsk: string;
  readonly issue: string;
  readonly issueArtifact: string;
  readonly issueFile: string;
  readonly longComment: string;
  readonly issueTone: string;
  readonly priority: string;
  readonly treeIssue: string;
  readonly treePost: string;
  readonly treeRequirement: string;
}

async function seedTree(): Promise<Pick<Seeded, "treeIssue" | "treePost" | "treeRequirement">> {
  const issue = (await createIssue({ project: "CORE", title: shown.treeIssue })).key;
  const posted = await fetch(new URL(`/api/v2/issues/${issue}/comments`, baseUrl), {
    body: JSON.stringify({ body: shown.treePost, under: `dispatch://${issue}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `the post in the tree: ${await posted.clone().text()}`).toBe(true);
  const post = ((await posted.json()) as { readonly id: string }).id;
  const proposed = await fetch(new URL(`/api/v2/issues/${issue}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: messageAuthor.actor,
      ops: [
        {
          kind: "requirement",
          op: "create",
          text: shown.treeRequirement,
          under: `dispatch://${issue}/comment/${post}`,
        },
      ],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(proposed.status, `the requirement in the tree: ${await proposed.clone().text()}`).toBe(
    200
  );
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await proposed.json();
  const [requirement] = answer.nodes;
  if (requirement === undefined) throw new Error("the proposal wrote no requirement");
  return {
    treeIssue: issue,
    treePost: post,
    treeRequirement: requirement.address.replace(/^dispatch:\/\//, ""),
  };
}

async function seedEveryRoute(dist: Dist, answerAgent: AnswerAgentStream): Promise<Seeded> {
  expect(process.env.PLAYWRIGHT_BASE_URL, "the walk needs an isolated stack").toBeUndefined();
  expect(process.env.DISPATCH_E2E_MODELS, "the walk uses the stand-in answer model").toBe("fake");
  expect(
    process.env.DISPATCH_E2E_DECISIONS,
    "the bar answers only beside its stand-in decision model"
  ).toBe("fake");
  await setModelRules([
    {
      model: "stand-in-command-bar",
      reply: { text: JSON.stringify({ answer: shown.answer, block: { kind: "none" } }) },
    },
  ]);
  await setLiveSessions([session]);
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "acme/architecture": {
      contents: "read",
      files: { "web.md": "---\ntitle: Web\n---\nThe dashboard.\n" },
      installation_id: 559,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "acme/architecture" });
  expect((await syncArchitectureSource("CORE", "acme/architecture")).last_error).toBeNull();
  const issue = await createIssue({
    project: "CORE",
    priority: 1,
    spec: `# Rollout\n\n${shown.spec}`,
    title: shown.issue,
  });
  const child = await createIssue({ parent: issue.key, project: "CORE", title: shown.child });
  const inheritedAsk = await createAsk(
    child.key,
    {
      options: [{ label: "Proceed" }, { label: "Wait" }],
      question: "Can the rollout proceed?",
    },
    messageAuthor
  );
  await createComment(issue.key, { body: shown.comment });
  const longComment = await createComment(
    issue.key,
    {
      body: [
        `\`\`\`mermaid\ngraph TD\n  ${diagram.from} --> ${diagram.to}\n\`\`\``,
        ...codeSamples.map(([language, text]) => `\`\`\`${language}\n${text}\n\`\`\``),
        longList,
      ].join("\n\n"),
    },
    messageAuthor
  );
  const issueArtifact = await createIssueArtifact(issue.key, {
    content: `# Rollout notes\n\n${shown.issueArtifact}\n`,
    name: "rollout-notes.md",
  });
  const issueFile = await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode("Text served by the other build.\n"),
    contentType: "text/plain",
    name: "rollout.txt",
  });
  const issueTone = await uploadIssueFile(issue.key, {
    bytes: new Uint8Array(testTone()),
    contentType: "audio/wav",
    name: "rollout.wav",
  });
  const document = await createProjectDocument("CORE", {
    content: `# Handbook\n\n${shown.document}\n\n${handbookTable}\n\ndispatch://issues?project=CORE\n`,
    name: "handbook.md",
  });
  const priority = await createPriority({
    description: "Every page is served from either build while a release overlaps the two.",
    owner: "alice",
    title: "Serve every page from both builds",
  });
  const advancing = await createIssue({ project: "CORE", title: "Pin assets to one process" });
  await patchIssue(advancing.key, { advances: [priority.id], status: "in_progress" });
  const broadcast = await createBroadcast({
    body: "Report **status**.",
    delivery: "steer",
    session_ids: [session.session_id],
  });
  await answerAgent(session.session_id, {
    history: {
      "picture-1": {
        frames: [],
        image: { data: PNG_RED },
        kind: "history",
        session_id: session.session_id,
        v: 1,
      },
    },
    replay: {
      frames: [
        {
          kind: "message",
          message: {
            at: 1_000,
            id: "u1000",
            parts: [{ text: "Read the release notes", type: "text" }],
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
            parts: [{ text: agentReply, type: "text" }],
            role: "assistant",
            streaming: false,
          },
          seq: 2,
          v: 1,
        },
        {
          kind: "message",
          message: {
            at: 3_000,
            id: "u3000",
            images: [
              {
                bytes: Buffer.byteLength(PNG_RED, "base64"),
                cursor: "picture-1",
                mimeType: "image/png",
              },
            ],
            parts: [
              { text: shown.picture, type: "text" },
              { text: "[image]", type: "text" },
            ],
            role: "user",
            streaming: false,
          },
          seq: 3,
          v: 1,
        },
      ],
      session_id: session.session_id,
      v: 1,
    },
  });
  const agentArtifact = await uploadAgentPicture(session.session_id, "shot.png");
  await seedDeliverySettings();
  if (hasChunk(dist, "DeliveryPage")) {
    await sql(
      `INSERT INTO delivery_pull_requests (
         repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
       ) VALUES
         ('acme/widgets', 1, 'feat: a shipped widget', 'https://github.com/acme/widgets/pull/1', 'octocat',
          '2024-06-01T00:00:00Z', '2024-06-01T01:00:00Z', 12, 3, false, null, ARRAY[]::text[], false),
         ('acme/widgets', 2, 'fix: a waiting widget', 'https://github.com/acme/widgets/pull/2', 'octocat',
          '2024-06-01T02:00:00Z', '2024-06-01T03:00:00Z', 4, 1, true, null, ARRAY[]::text[], false)`
    );
  }
  return {
    agentArtifact,
    broadcast: broadcast.id,
    document: document.artifact.slug,
    inheritedAsk: inheritedAsk.id,
    issue: issue.key,
    issueArtifact: issueArtifact.artifact.slug,
    issueFile: issueFile.artifact.slug,
    longComment: longComment.id,
    issueTone: issueTone.artifact.slug,
    priority: priority.id,
    ...(await seedTree()),
  };
}

interface Visit {
  readonly route: WalkRoutePath;
  readonly url: string;
  readonly shows: (page: Page) => readonly Locator[];
  readonly loads?: readonly LazyPiece[];
  readonly press?: (page: Page) => Locator;
  readonly asks?: string;
  readonly after?: (page: Page) => Promise<void>;
  readonly leaves?: (page: Page, reads: VisitReads) => Promise<void>;
  readonly outline?: true;
  readonly addsNoAsset?: true;
}

const walkParts = ["the visits that load every asset", "the visits that add no asset"] as const;

type WalkPart = (typeof walkParts)[number];

function partOf(visit: Visit): WalkPart {
  return visit.addsNoAsset ? "the visits that add no asset" : "the visits that load every asset";
}

function heading(page: Page, name: string): Locator {
  return page.getByRole("heading", { exact: true, level: 1, name });
}

function issueHeading(page: Page, name: string): Locator {
  return page.getByTestId("issue-header").getByRole("heading", { exact: true, level: 1, name });
}

function openDocument(page: Page, text: string): readonly Locator[] {
  return [documentEditor(page).filter({ hasText: text }), connectedDot(page)];
}

function searchBar(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Search" });
}

async function pressFor(page: Page, visit: Visit): Promise<void> {
  if (visit.press !== undefined) await visit.press(page).click();
  if (visit.asks !== undefined) {
    await searchBar(page).getByRole("combobox", { name: "Search" }).fill(visit.asks);
  }
}

const deliveryWindow = "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";

const highlighterWorker = /^\/assets\/code-highlighting\.worker-[A-Za-z0-9_-]+\.js$/;

function highlightsCode(dist: Dist): boolean {
  return [...dist.files.keys()].some((file) => highlighterWorker.test(file));
}

const issueMapChunk = /^\/assets\/IssueMap-[A-Za-z0-9_-]+\.js$/;

const keptEditsChunk = /^\/assets\/KeptEditsPage-[A-Za-z0-9_-]+\.js$/;

const pipelinePageChunk = /^\/assets\/PipelinePage-[A-Za-z0-9_-]+\.js$/;

const goingCardChunk = /^\/assets\/GoingCard-[A-Za-z0-9_-]+\.js$/;

const accountActionsChunk = /^\/assets\/AccountActions-[A-Za-z0-9_-]+\.js$/;

function hasChunk(dist: Dist, name: string): boolean {
  return [...dist.files.keys()].some(
    (path) => path.startsWith(`/assets/${name}-`) && path.endsWith(".js")
  );
}

const tooltipPopupChunk = /^\/assets\/TooltipPopup-[A-Za-z0-9_-]+\.js$/;

const prListChunk = /^\/assets\/PRList-[A-Za-z0-9_-]+\.js$/;

const threadsTabChunk = /^\/assets\/ThreadsTab-[A-Za-z0-9_-]+\.js$/;

const conversationTreeChunk = /^\/assets\/ConversationTreeTab-[A-Za-z0-9_-]+\.js$/;

const treeViewChunk = /^\/assets\/TreeViewTab-[A-Za-z0-9_-]+\.js$/;

const datePickerChunk = /^\/assets\/DateMentionPicker-[A-Za-z0-9_-]+\.js$/;
const issueQueryTableChunk = /^\/assets\/IssueQueryTable-[A-Za-z0-9_-]+\.js$/;

function treeRow(page: Page, row: string): Locator {
  return page.locator(`[data-conversation-tree] [data-tree-row="${row}"]`);
}

const agentImagesChunk = /^\/assets\/agent-images-[A-Za-z0-9_-]+\.js$/;

const membersChunk = /^\/assets\/MembersSection-[A-Za-z0-9_-]+\.js$/;

async function seedCheckInVisit(issue: string): Promise<Visit> {
  const thread = await seedCommentThread(
    issue,
    "Is the canary ready?",
    "The canary checks have passed.",
    session
  );
  const destination = await seedCommentThread(
    issue,
    "When will the rollout end?",
    "We will post the final status here.",
    session
  );
  const process = "a";
  await turnOnCheckIn("alice", issue, thread, session.session_id, process);
  const { check_in: checkIn } = await issueCheckIn(issue, "alice", process);
  if (checkIn === null) throw new Error(`No check-in for ${issue}`);
  await moveCheckInClock(checkIn.interval_hours * 3600 + 60, process);
  try {
    expect(await recordReminder(issue, session.session_id, checkIn.id, process)).toMatchObject({
      status: 201,
    });
  } finally {
    await moveCheckInClock(0, process);
  }
  const currentRow = replyRowId(thread);
  const destinationRow = replyRowId(destination);
  return {
    after: async (page) => {
      const pane = inboxPane(page);
      await selectRow(page, currentRow);
      const card = pane.locator(`[data-inbox-thread-card="${thread}"]`);
      await expect(card.locator("[data-check-in-foot-line]").getByRole("button")).toBeVisible();
      const reminder = card.locator("[data-check-in-line]");
      await reminder.getByRole("button").click();
      await expect(reminder.locator("[data-check-in-reminder]")).toBeVisible();

      await selectRow(page, destinationRow);
      const menu = await openCardMore(pane.locator(`[data-inbox-thread-card="${destination}"]`));
      await expect(menu.getByRole("menuitem", { exact: true, name: "Move it here" })).toBeVisible();
    },
    route: "/replies",
    shows: (page) => [inboxRow(page, currentRow), inboxRow(page, destinationRow)],
    url: "/replies",
  };
}

async function withEarlierReleaseAnswerCard(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "on");
      } catch {}
    },
    { key: `dispatch.search.answer-card:${login.toLowerCase()}` }
  );
}

async function asAdministrator(context: BrowserContext): Promise<void> {
  await context.route("**/api/v2/me", (route) =>
    route.fulfill({
      json: {
        admin: true,
        cut: null,
        kind: "user",
        member_kind: "full",
        person: "alice",
        project: null,
        project_scope: null,
        scopes: [],
        service: null,
        session: null,
        sign_in_required: false,
      },
    })
  );
  await context.route("**/api/v2/members?*", (route) =>
    route.fulfill({ json: { items: [], limit: 100, offset: 0, total: 0 } })
  );
}

function visits(seed: Seeded, dist: Dist, checkIn?: Visit): readonly Visit[] {
  const issue = `/issues/${seed.issue}`;
  const agent = `/agents/${session.session_id}`;
  const highlights = highlightsCode(dist);
  const drawsPictures = [...dist.files.keys()].some((file) => agentImagesChunk.test(file));
  const drawsMedia = [...dist.files.keys()].some((file) => /\/MediaView-[^/]+\.js$/.test(file));
  const maps = [...dist.files.keys()].some((file) => issueMapChunk.test(file));
  const keepsEdits = [...dist.files.keys()].some((file) => keptEditsChunk.test(file));
  const pipelinePage = [...dist.files.keys()].some((file) => pipelinePageChunk.test(file));
  const deliveryPage = hasChunk(dist, "DeliveryPage");
  const machinesPage = hasChunk(dist, "MachinesPage");
  const answersInBar = [...dist.files.keys()].some((file) => goingCardChunk.test(file));
  const accountActions = [...dist.files.keys()].some((file) => accountActionsChunk.test(file));
  const tooltipPopup = [...dist.files.keys()].some((file) => tooltipPopupChunk.test(file));
  const prList = [...dist.files.keys()].some((file) => prListChunk.test(file));
  const threadsTab = [...dist.files.keys()].some((file) => threadsTabChunk.test(file));
  const members = [...dist.files.keys()].some((file) => membersChunk.test(file));
  const drawsTree = [...dist.files.keys()].some((file) => conversationTreeChunk.test(file));
  const drawsTreeViews = [...dist.files.keys()].some((file) => treeViewChunk.test(file));
  const drawsDatePicker = [...dist.files.keys()].some((file) => datePickerChunk.test(file));
  const drawsIssueQueries = [...dist.files.keys()].some((file) => issueQueryTableChunk.test(file));
  const drawsTableControls = hasChunk(dist, "MarkdownTableFrame");
  const commandBarHistory = hasChunk(dist, "HistoryPage");
  return [
    {
      after: async (page) => {
        if (accountActions) {
          const trigger = page.getByRole("button", { exact: true, name: "Dispatch" });
          await trigger.focus();
          await page.keyboard.press("Enter");
          const menu = page.getByRole("menu", { name: "Account" });
          await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeVisible();
          await page.keyboard.press("Escape");
          await expect(menu).toBeHidden();
          await expect(trigger).toBeFocused();
        }
        if (!tooltipPopup) return;
        const tag = page.locator(`[data-inbox-row="${seed.inheritedAsk}"] [data-inbox-priority]`);
        const words = `P1, from ${seed.issue}`;
        await expect(tag).toHaveAccessibleName(words);
        await tag.hover();
        await expect(page.getByRole("tooltip").filter({ hasText: words })).toBeVisible();
      },
      route: "/",
      shows: (page) => [heading(page, "Inbox")],
      url: "/",
    },
    {
      addsNoAsset: true,
      press: (page) => controlRow(page).getByRole("button", { exact: true, name: "New message" }),
      route: "/",
      shows: (page) => [
        page
          .getByRole("dialog", { exact: true, name: "New message" })
          .getByRole("button", { name: /^Recipients/ }),
      ],
      url: "/",
    },
    {
      addsNoAsset: true,
      route: "/answers",
      shows: (page) => [
        page
          .getByRole("button", { exact: true, name: "Done", pressed: true })
          .or(heading(page, "Answered by you")),
      ],
      url: "/answers",
    },
    {
      route: "/command-bar",
      shows: (page) =>
        commandBarHistory
          ? [
              heading(page, "Command bar"),
              page
                .getByTestId("command-bar-history")
                .getByText("Your conversations with the command bar. Only you see them."),
            ]
          : [heading(page, "Page not found")],
      url: "/command-bar",
    },
    {
      loads: ["side-panel"],
      route: "/command-bar/:id",
      shows: (page) =>
        commandBarHistory
          ? [
              page
                .getByTestId("command-bar-conversation")
                .getByRole("link", { exact: true, name: "Command bar" }),
              page
                .getByTestId("command-bar-conversation")
                .getByText(
                  "Dispatch cannot show this. The conversation had no new turn for 7 days, or it used something that you can no longer open."
                ),
            ]
          : [heading(page, "Page not found")],
      url: "/command-bar/00000000-0000-4000-8000-000000000000",
    },
    {
      route: "/unsent-edits",
      shows: (page) =>
        keepsEdits
          ? [
              heading(page, "Unsent edits that could not be sent"),
              page.getByText("No unsent edits are kept in this browser."),
            ]
          : [heading(page, "Page not found")],
      url: "/unsent-edits",
    },
    {
      addsNoAsset: true,
      route: "/unsent-edits/:artifactId",
      shows: (page) =>
        keepsEdits
          ? [
              heading(page, "Unsent edits that could not be sent"),
              page.getByRole("link", { name: "All unsent edits" }),
            ]
          : [heading(page, "Page not found")],
      url: "/unsent-edits/00000000-0000-4000-8000-000000000000",
    },
    {
      addsNoAsset: true,
      route: "/replies",
      shows: (page) => [heading(page, "Inbox")],
      url: "/replies",
    },
    ...(checkIn === undefined ? [] : [checkIn]),
    { route: "/agents", shows: (page) => [heading(page, "Agents")], url: "/agents" },
    {
      addsNoAsset: true,
      route: "/agents/workspace",
      shows: (page) => [page.getByText("Open an agent from Agents or the sidebar.")],
      url: "/agents/workspace",
    },
    {
      loads: ["headless-markdown"],
      route: "/agents/broadcasts",
      shows: (page) => [
        heading(page, "Broadcasts"),
        page
          .getByRole("region", { exact: true, name: "Broadcasts" })
          .locator("[data-markdown-preview] strong", { hasText: "status" }),
      ],
      url: "/agents/broadcasts",
    },
    {
      route: "/agents/broadcasts/:id",
      shows: (page) => [
        page.getByRole("region", { exact: true, name: "Broadcast" }),
        heading(page, "Broadcast to 1 agent"),
      ],
      url: `/agents/broadcasts/${seed.broadcast}`,
    },
    {
      loads: ["markdown-worker"],
      route: "/agents/:sessionId/live",
      shows: (page) => [
        page.getByTestId("agent-message-assistant").filter({ hasText: shown.agentReply }),
        page
          .getByTestId("agent-message-assistant")
          .locator("li")
          .nth(agentReplyNotes - 1),
        drawsPictures
          ? page.getByRole("img", { name: /^PNG from the conversation/ })
          : page.getByTestId("agent-message-user").filter({ hasText: shown.picture }),
      ],
      url: `${agent}/live`,
    },
    {
      route: "/agents/:sessionId/artifacts/:slug",
      shows: (page) => [
        page.getByRole("heading", { name: "shot.png" }),
        page.getByRole("img", { name: "shot.png version 1" }),
      ],
      url: `${agent}/artifacts/${seed.agentArtifact}`,
    },
    {
      route: "/machines",
      shows: (page) =>
        machinesPage
          ? [
              heading(page, "Machines"),
              page.locator(`[data-testid="machine-row"][data-machine="${machine}"]`),
            ]
          : [
              heading(page, "Agents"),
              page
                .getByTestId("agents-machine-heading")
                .getByRole("link", { exact: true, name: machine }),
            ],
      url: "/machines",
    },
    {
      route: "/machines/:machine",
      shows: (page) => [
        heading(page, machine),
        page
          .getByTestId("window-layout")
          .locator(`[data-testid="window-pane"][data-agent="${session.session_id}"]`),
      ],
      url: `/machines/${machine}`,
    },
    {
      addsNoAsset: true,
      route: "/issues/:key/*",
      shows: (page) => [issueHeading(page, shown.issue)],
      url: issue,
    },
    {
      addsNoAsset: true,
      loads: ["dashboard"],
      route: "/issues/:key/*",
      shows: (page) => [
        page.locator("#issue-dashboard-panel").getByRole("region", {
          exact: true,
          name: "Waiting on you",
        }),
      ],
      url: `${issue}/dashboard`,
    },
    {
      addsNoAsset: true,
      loads: ["editor"],
      route: "/issues/:key/*",
      shows: (page) => openDocument(page, shown.spec),
      url: `${issue}/spec`,
    },
    {
      after: async (page) => {
        const composer = page.getByRole("form", { name: "Comment composer" });
        const draft = composer.getByRole("textbox", { exact: true, name: "Comment" });
        await draft.fill(`[@${session.title}](dispatch://agent/${session.session_id})`);
        try {
          await expect(composer.getByRole("list", { name: "Mention targets" })).toHaveText(
            `session:${session.session_id}`
          );
        } finally {
          await draft.clear();
        }
        if (!drawsDatePicker) return;
        const field = commentField(page);
        await field.pressSequentially("@date");
        await refPicker(page).getByRole("option", { exact: true, name: "Date" }).click();
        const dialog = page.getByRole("dialog", { exact: true, name: "Pick a date" });
        await expect(dialog).toBeVisible();
        await dialog.getByLabel("Date", { exact: true }).press("Escape");
        await expect(dialog).toBeHidden();
        await field.clear();
      },
      loads: ["code-highlighting", "mermaid"],
      press: (page) =>
        page
          .locator(`[data-turn="comment:${seed.longComment}"]`)
          .getByRole("button", { exact: true, name: "Expand thread" }),
      route: "/issues/:key/*",
      shows: (page) => [
        page.locator("#issue-conversation-panel").getByText(shown.comment),
        page.locator("#issue-conversation-panel li").nth(longListItems - 1),
        page
          .locator("#issue-conversation-panel")
          .getByRole("img", { exact: true, name: "Rendered Mermaid diagram" })
          .filter({ hasText: diagram.from })
          .filter({ hasText: diagram.to }),
        ...codeSamples.map(([language]) => {
          const block = page.locator(`#issue-conversation-panel pre[data-language="${language}"]`);
          return highlights ? block.locator(".proof-code-token").first() : block;
        }),
      ],
      url: `${issue}/conversation`,
    },
    {
      loads: ["issue-threads"],
      route: "/issues/:key/*",
      shows: (page) =>
        threadsTab
          ? [page.getByRole("list", { name: "Threads" }).getByText(shown.comment)]
          : [heading(page, "Page not found")],
      url: `${issue}/threads?threads=1`,
    },
    {
      loads: ["conversation-tree"],
      route: "/issues/:key/*",
      shows: (page) =>
        drawsTree
          ? [
              treeRow(page, `comment/${seed.treePost}`).getByText(shown.treePost),
              treeRow(page, seed.treeRequirement).getByText(shown.treeRequirement),
            ]
          : [issueHeading(page, shown.treeIssue), page.locator("#issue-conversation-panel")],
      url: `/issues/${seed.treeIssue}/conversation?conversation=tree`,
    },
    {
      loads: ["conversation-tree-views"],
      route: "/issues/:key/*",
      shows: (page) =>
        drawsTreeViews
          ? [
              page
                .locator(
                  `[data-tree-view="spec"] [data-view-requirement="${seed.treeRequirement}"]`
                )
                .getByText(shown.treeRequirement),
            ]
          : [issueHeading(page, shown.treeIssue)],
      url: `/issues/${seed.treeIssue}/spec?conversation=tree`,
    },
    {
      loads: ["issue-map"],
      route: "/issues/:key/*",
      shows: (page) => [
        page.locator("#issue-children-panel > ul > li").getByText(shown.child),
        ...(maps
          ? [
              page
                .locator("#issue-children-panel")
                .getByTestId("issue-map")
                .locator("[data-map-card]")
                .getByText(shown.child, { exact: true }),
            ]
          : []),
      ],
      url: `${issue}/children`,
    },
    {
      addsNoAsset: true,
      route: "/issues/:key/*",
      shows: (page) => [page.getByTestId(`artifact-${seed.issueArtifact}`)],
      url: `${issue}/artifacts`,
    },
    {
      addsNoAsset: true,
      loads: ["editor"],
      route: "/issues/:key/*",
      shows: (page) => openDocument(page, shown.issueArtifact),
      url: `${issue}/artifacts/${seed.issueArtifact}`,
    },
    {
      route: "/issues/:key/*",
      shows: (page) => [
        page.getByRole("heading", { name: "rollout.txt" }),
        ...([...dist.files.keys()].some((file) => /\/FileText-[^/]+\.js$/.test(file))
          ? [page.getByText("Text served by the other build.", { exact: true })]
          : []),
      ],
      url: `${issue}/artifacts/${seed.issueFile}`,
    },
    ...(drawsMedia
      ? [
          {
            route: "/issues/:key/*" as const,
            shows: (page: Page) => [
              page.getByRole("heading", { name: "rollout.wav" }),
              page.locator("audio[controls][data-file-view-drawn]"),
            ],
            url: `${issue}/artifacts/${seed.issueTone}`,
          },
        ]
      : []),
    {
      route: "/issues/:key/*",
      shows: (page) => [page.getByRole("list", { name: "Issue activity" })],
      url: `${issue}/activity`,
    },
    {
      route: "/priorities",
      shows: (page) => [
        heading(page, "Priorities"),
        page.locator('section[aria-label="Priorities"]'),
        page.getByRole("table", { name: "Priorities table" }),
        page.getByRole("tablist", { name: "Priorities page" }),
      ],
      url: "/priorities",
    },
    {
      route: "/priorities/:id",
      shows: (page) => [
        page.getByTestId("priority-header").getByRole("heading", { level: 1 }),
        page.getByTestId("priority-header").getByRole("button", { name: /^Owner / }),
        page.locator('section[aria-label="Description"]'),
        page.locator('section[aria-label="Work advancing this priority"]'),
        page.getByRole("complementary", { name: "Margin" }),
      ],
      url: `/priorities/${seed.priority}`,
    },
    {
      route: "/projects/:key",
      shows: (page) => [
        heading(page, "Core"),
        page.getByRole("tab", { name: "Architecture", selected: true }),
      ],
      url: "/projects/CORE",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/architecture",
      shows: (page) => [
        page.getByTestId("architecture-source").filter({ hasText: "acme/architecture/main" }),
      ],
      url: "/projects/CORE/architecture",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/issues",
      shows: (page) => [
        page.locator("#project-issues-panel").getByText(shown.issue, { exact: true }).first(),
      ],
      url: "/projects/CORE/issues",
    },
    {
      route: "/projects/:key/access",
      shows: (page) => [
        page
          .getByRole("heading", { exact: true, name: "People on the access list" })
          .or(heading(page, "Page not found")),
      ],
      url: "/projects/CORE/access",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/finished",
      shows: (page) => {
        const done = page.getByRole("table", { exact: true, name: "Done issues table" });
        if (dist === given.dists.a) return [done];
        const finished = page.getByRole("table", { exact: true, name: "Finished issues" });
        return [done.or(finished).or(heading(page, "Page not found"))];
      },
      url: "/projects/CORE/finished",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/documents",
      shows: (page) => [
        page.locator("#project-documents-panel").getByRole("listitem", { name: "handbook.md" }),
      ],
      url: "/projects/CORE/documents",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/delivery",
      shows: (page) =>
        pipelinePage
          ? [heading(page, "Page not found")]
          : [
              page
                .getByRole("region", { name: "Project delivery" })
                .or(page.getByRole("tab", { name: "Issues", selected: true })),
            ],
      url: "/projects/CORE/delivery",
    },
    {
      addsNoAsset: true,
      route: "/projects/:key/pipeline",
      shows: (page) =>
        pipelinePage
          ? [heading(page, "Page not found")]
          : [
              page
                .getByRole("region", { name: "Project pipeline" })
                .or(page.getByRole("tab", { name: "Issues", selected: true })),
            ],
      url: "/projects/CORE/pipeline",
    },
    {
      after: async (page) => {
        if (!drawsTableControls) return;
        const frame = documentEditor(page).locator("[data-markdown-table-frame]");
        await frame.getByRole("button", { exact: true, name: "Sort by Step" }).click();
        await expect(
          frame.getByRole("button", { exact: true, name: "Sorted by Step, A to Z" })
        ).toBeVisible();
      },
      loads: ["editor", "issue-query-table", "table-controls"],
      route: "/projects/:key/documents/:slug",
      shows: (page) => {
        const content = openDocument(page, shown.document);
        if (!drawsIssueQueries) return content;
        return [
          ...content,
          page
            .getByRole("table", { name: "Issues: Project CORE table" })
            .getByText(shown.issue, { exact: true }),
        ];
      },
      url: `/projects/CORE/documents/${seed.document}`,
    },
    {
      addsNoAsset: true,
      route: "/credentials/*",
      shows: (page) => [heading(page, "Inbox")],
      url: "/credentials/record-old-broker",
    },
    {
      route: "/credentials/machine",
      shows: (page) => [
        heading(page, "Machine logins").or(heading(page, "Enter machine login code")),
      ],
      url: "/credentials/machine",
    },
    {
      route: "/settings",
      shows: (page) => [
        heading(page, "Settings"),
        ...(members ? [page.getByRole("heading", { exact: true, level: 2, name: "Members" })] : []),
      ],
      url: "/settings",
    },
    {
      after: async (page) => {
        if (!deliveryPage) await expect(page).toHaveURL((url) => url.pathname === "/");
        if (prList || deliveryPage) {
          await page.getByRole("button", { exact: true, name: "List" }).click();
        }
        if (prList) {
          await expect(page.getByRole("table", { name: "Merged pull requests" })).toBeVisible();
        }
        if (!deliveryPage) return;
        await expect(page).toHaveURL(
          (url) =>
            url.pathname === "/delivery" &&
            url.searchParams.get("from") === "2024-06-01T00:00:00Z" &&
            url.searchParams.get("to") === "2024-06-02T00:00:00Z" &&
            url.searchParams.get("mode") === "list"
        );
        await expect(page.locator("tbody tr[data-pr-row]")).toHaveCount(2);
        await expect(
          page
            .locator('tbody tr[data-pr-row="acme/widgets#1"]')
            .getByText("feat: a shipped widget", { exact: true })
        ).toBeVisible();
        await expect(
          page
            .locator('tbody tr[data-pr-row="acme/widgets#2"]')
            .getByText("fix: a waiting widget", { exact: true })
        ).toBeVisible();
      },
      loads: ["delivery-timeline", "delivery-list"],
      route: "/delivery",
      shows: (page) =>
        deliveryPage
          ? [
              heading(page, "Delivery timeline"),
              page.getByTestId("delivery-chart").locator("canvas").first(),
            ]
          : [heading(page, "Inbox")],
      url: deliveryPage ? `/delivery?${deliveryWindow}` : "/delivery",
    },
    {
      route: "*",
      shows: (page) => [heading(page, pipelinePage ? "Pipeline" : "Page not found")],
      url: "/pipeline",
    },
    {
      route: "/people/:login",
      shows: (page) => [
        heading(page, "alice"),
        page.getByRole("list", { name: "Person nodes" }).getByText(shown.comment),
      ],
      url: "/people/alice",
    },
    {
      addsNoAsset: true,
      route: "*",
      shows: (page) => [heading(page, "Page not found")],
      url: "/no-such-page",
    },
    {
      after: async (page) => {
        if (answersInBar) {
          await expect(searchBar(page).getByTestId("going-answer-text")).toHaveText(shown.answer);
        }
      },
      asks: askedInBar,
      leaves: async (page, { ended }) => {
        const search = searchBar(page);
        if (ended.length === 0 || (await search.isVisible())) {
          await search.getByRole("combobox", { name: "Search" }).press("Escape");
        }
        await expect(search).toBeHidden();
      },
      loads: ["answer-card"],
      press: (page) => page.getByRole("button", { name: /^Search/ }),
      route: "/settings",
      shows: (page) =>
        answersInBar
          ? [
              searchBar(page).getByTestId("going-answer").and(page.locator('[data-state="ended"]')),
              searchBar(page).getByTestId("going-answer-text").filter({ hasText: shown.answer }),
            ]
          : [searchBar(page).locator(`[id^="search-option-issue-${seed.issue}"]`)],
      url: "/settings",
    },
    {
      outline: true,
      route: "/issues/:key/*",
      shows: (page) => [
        page
          .locator("[data-issue-page]")
          .getByRole("heading", { exact: true, level: 1, name: shown.issue }),
      ],
      url: issue,
    },
  ];
}

function isAsset(url: URL): boolean {
  return url.origin === dashboardOrigin && url.pathname.startsWith("/assets/");
}

async function refusedBeside(page: Page, reads: VisitReads): Promise<readonly string[]> {
  if (reads.ended.length === 0) return [];
  await expect.poll(() => reads.unanswered.size, "every read of the visit is answered").toBe(0);
  await expect(page.locator("#root")).not.toBeEmpty();
  await expect(page.getByTestId("error-boundary")).toHaveCount(0);
  return refusalsOf(reads);
}

function watchPage(page: Page, dist: Dist): WatchedReads {
  return watchReads(page, {
    origin: dashboardOrigin,
    releasePage: pairVerdict(given.dists.a, dist).verdict === "two builds",
  });
}

interface VisitSteps {
  readonly go: () => Promise<unknown>;
  readonly settled: (reads: VisitReads) => boolean | undefined;
  readonly broken: (reads: VisitReads) => boolean;
  readonly last?: () => Promise<void>;
}

async function openVisit(
  page: Page,
  visit: Visit,
  watched: WatchedReads,
  { broken, go, last, settled }: VisitSteps
): Promise<{ readonly problems: readonly string[]; readonly reads: VisitReads }> {
  const shows = visit.shows(page);
  const problems: string[] = [];
  let reads = watched.visit();
  try {
    watched.leave();
    await go();
    const opened = watched.visit();
    reads = opened;
    await unlessEnded(opened, async () => {
      await pressFor(page, visit);
      await expect
        .poll(
          async () => {
            if (opened.ended.length > 0) return true;
            const end = settled(opened);
            if (end !== undefined) return end;
            for (const locator of shows) if (!(await locator.isVisible())) return false;
            return true;
          },
          { intervals: [20, 50, 100] }
        )
        .toBe(true);
    });
    if (!broken(opened)) {
      await expect(page.locator("#root")).not.toBeEmpty();
      await unlessEnded(opened, () => visit.after?.(page));
      problems.push(...(await refusedBeside(page, opened)));
      await visit.leaves?.(page, opened);
      await last?.();
    }
  } catch (error) {
    for (const locator of shows) {
      if (!(await locator.isVisible())) problems.push(`${locator} is not visible`);
    }
    problems.push(String(error));
  }
  return { problems, reads };
}

function sayExcused(where: string, excused: readonly ExcusedVisit[]): void {
  const said = excusedLines(where, excused);
  test.info().annotations.push({ description: said, type: "excused visits" });
  console.log(said);
}

const rumForwardPath = "/api/v2/rum/forward";

const rumSDKChunk = /^\/assets\/dispatch-rum-sdk-[^/]+\.js$/;

function startsRum(target: DispatchProcess): boolean {
  if (binaryB !== undefined) return false;
  return target === "a" || [...given.dists.b.files.keys()].some((file) => rumSDKChunk.test(file));
}

async function expectInboxRum(
  page: Page,
  rumReplies: ReadonlyMap<string, number>,
  pageProcess: DispatchProcess
): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            (window as Window & { DD_RUM?: DatadogRum }).DD_RUM?.getInternalContext()?.view?.name
        ),
      { message: "the real RUM SDK has started the Inbox view" }
    )
    .toBe("/");
  const direct = await page.evaluate(async () => {
    const response = await fetch("/api/v2/rum", { method: "POST" });
    return response.status;
  });
  expect(direct, "a browser cannot post directly to the fixture intake").toBe(403);
  await page.evaluate(() => {
    window.dispatchEvent(new PageTransitionEvent("pagehide"));
  });
  await expect
    .poll(() => [...rumReplies.values()], {
      message: "Dispatch's same-origin forward returned the local intake's Inbox view receipt",
    })
    .toContain(202);
  const log = await fetch(new URL("/_proxy/requests", baseUrl));
  expect(log.status).toBe(200);
  const forwarded = (await log.json()) as ProxiedRequest[];
  expect(
    forwarded.some(
      ({ method, path, upstream }) =>
        method === "POST" && upstream === pageProcess && rumReplies.get(path) === 202
    ),
    `Dispatch ${pageProcess.toUpperCase()} forwarded the Inbox view`
  ).toBe(true);
}

function walkOf(seed: Seeded, dist: Dist, checkIn?: Visit): readonly Visit[] {
  const planned = visits(seed, dist, checkIn);
  expect(
    walkRoutes.filter((route) => !planned.some((visit) => visit.route === route.path)),
    "every route of e2e/two-builds-routes.ts has a visit"
  ).toEqual([]);
  expect(
    Object.keys(lazyPieces).filter((piece) =>
      planned.every((visit) => !visit.loads?.includes(piece as LazyPiece))
    ),
    "every lazy piece of e2e/two-builds-routes.ts has a visit that loads it"
  ).toEqual([]);
  expect(
    planned.findIndex((visit) => visit.outline),
    "the visit that turns the new issue page on is the walk's last"
  ).toBe(planned.length - 1);
  return planned;
}

function measuredLoad<T>(
  page: Page,
  dist: Dist,
  pageProcess: DispatchProcess,
  assetProcess: DispatchProcess,
  side: string,
  navigate: () => Promise<T>
): Promise<T> {
  return measureBrowserLoad(
    page,
    {
      apiProcess: pageProcess,
      assetProcess,
      dist,
      origin: baseUrl,
      pageProcess,
      runtimeRum: binaryB === undefined,
      side,
    },
    test.info(),
    navigate
  );
}

const assetTrailKept = 6;

const missedReported = 20;

async function walk(
  browser: Browser,
  pageProcess: DispatchProcess,
  assetProcess: DispatchProcess,
  part: WalkPart,
  answerAgent: AnswerAgentStream
): Promise<void> {
  const dist = given.dists[pageProcess];
  const seed = await seedEveryRoute(dist, answerAgent);
  const checkIn =
    part === "the visits that load every asset" &&
    ["CheckInDivider", "CheckInFoot", "CheckInMoreSection"].some((name) => hasChunk(dist, name))
      ? await seedCheckInVisit(seed.issue)
      : undefined;
  const planned = walkOf(seed, dist, checkIn).filter((visit) => partOf(visit) === part);

  const assetsFrom = `Dispatch ${assetProcess.toUpperCase()}`;
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: pageProcess }]);
  await signIn(context, "alice");
  await withEarlierReleaseAnswerCard(context, "alice");
  await asAdministrator(context);
  const offOriginRum = new Set<string>();
  await context.route(
    (url) =>
      url.origin !== dashboardOrigin &&
      (url.pathname.startsWith("/api/v2/rum") || url.hostname.startsWith("browser-intake-")),
    (route) => {
      offOriginRum.add(new URL(route.request().url()).origin);
      return route.abort();
    }
  );
  await context.route(isAsset, (route) =>
    route.continue({ headers: { ...route.request().headers(), [processPinHeader]: assetProcess } })
  );
  const page = await context.newPage();
  const watched = watchPage(page, dist);

  const answers = new Map<string, number[]>();
  const trails = new Map<string, { requests: number; readonly events: string[] }>();
  let visitAt = "no visit";
  const trace = (path: string, event: string) => {
    const trail = trails.get(path) ?? { events: [], requests: 0 };
    trails.set(path, trail);
    if (trail.events.length < assetTrailKept) trail.events.push(`${event} during ${visitAt}`);
    return trail;
  };
  const rumReplies = new Map<string, number>();
  const pending = new Map<Request, number>();
  let documents = 0;
  let awaitingCommit = false;
  let problems: string[] = [];
  let uncaught: Error[] = [];
  page.on("framenavigated", (frame) => {
    if (frame !== page.mainFrame() || !awaitingCommit) return;
    awaitingCommit = false;
    documents += 1;
    for (const [request, document] of pending) if (document < documents) pending.delete(request);
  });
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!isAsset(url)) return;
    pending.set(request, documents);
    trace(url.pathname, "requested").requests += 1;
  });
  page.on("requestfinished", (request) => pending.delete(request));
  page.on("requestfailed", (request) => {
    const document = pending.get(request);
    pending.delete(request);
    const url = new URL(request.url());
    if (!isAsset(url)) return;
    trace(url.pathname, `failed: ${request.failure()?.errorText}`);
    if (document === documents) {
      problems.push(`${url.pathname} from ${assetsFrom} failed: ${request.failure()?.errorText}`);
    }
  });
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      url.origin === dashboardOrigin &&
      url.pathname === rumForwardPath &&
      response.request().method() === "POST"
    ) {
      rumReplies.set(`${url.pathname}${url.search}`, response.status());
    }
    if (!isAsset(url)) return;
    answers.set(url.pathname, [...(answers.get(url.pathname) ?? []), response.status()]);
    const proxy = response.headers()[responseAttributionHeader.toLowerCase()];
    trace(url.pathname, `answered ${response.status()}, proxy ${proxy ?? "attribution absent"}`);
    if (response.status() >= 400) {
      problems.push(`${url.pathname} from ${assetsFrom} answered ${response.status()}`);
    }
  });
  page.on("pageerror", (error) => uncaught.push(error));

  const unloaded = () =>
    [...dist.files.keys()].filter(
      (file) =>
        /\.(js|css)$/.test(file) &&
        !unreachable.some(({ file: pattern }) => pattern.test(file)) &&
        !answers.get(file)?.includes(200)
    );
  const failures: { readonly url: string; readonly problems: readonly string[] }[] = [];
  const excused: ExcusedVisit[] = [];
  const owed = new Set<string>();
  try {
    for (const [index, visit] of planned.entries()) {
      visitAt = `visit ${index + 1}/${planned.length} ${visit.url}`;
      problems = [];
      uncaught = [];
      const opened = await openVisit(page, visit, watched, {
        broken: (reads) => problems.length + uncaughtBeside(reads, uncaught).length > 0,
        go: async () => {
          if (visit.outline) await withIssuePage(page.context(), "alice");
          awaitingCommit = true;
          if (visit !== planned[0]) return page.goto(visit.url);
          return measuredLoad(page, dist, pageProcess, assetProcess, "walk first page", () =>
            page.goto(visit.url)
          );
        },
        last: async () => {
          if (visit.route === "/" && startsRum(pageProcess)) {
            await expectInboxRum(page, rumReplies, pageProcess);
          }
          await expect.poll(() => pending.size).toBe(0);
        },
        settled: (reads) => {
          if (problems.length > 0) return true;
          return uncaught.length > 0 ? reads.unanswered.size === 0 : undefined;
        },
      });
      const { reads } = opened;
      problems.push(...opened.problems);
      problems.push(...uncaughtBeside(reads, uncaught));
      if (problems.length > 0) failures.push({ problems, url: visit.url });
      else if (reads.ended.length > 0) {
        excused.push(excusedVisit(visit.url, reads));
        for (const file of filesReachedBy(dist, reads.assets)) owed.add(file);
      }
    }
    if (excused.length > 0 && part === "the visits that load every asset") {
      const files = unloaded().filter((file) => owed.has(file));
      visitAt = "the fetch of the files that the excused visits did not load";
      await page.evaluate(async (paths) => {
        for (const path of paths) await fetch(path, { cache: "no-store" });
      }, files);
      console.log(
        `${files.length} of the ${owed.size} files that the excused visits reach were loaded by no ` +
          `visit, fetched from ${assetsFrom}: ${files.join(", ") || "none"}`
      );
    }
  } finally {
    await context.close();
  }

  sayExcused(`${part}, page from Dispatch ${pageProcess.toUpperCase()}`, excused);
  expect.soft([...offOriginRum], "the SDK did not try to send RUM off origin").toEqual([]);
  expect
    .soft(
      failures,
      `${part} render with their page from Dispatch ${pageProcess.toUpperCase()} and each asset ` +
        `from ${assetsFrom}`
    )
    .toEqual([]);
  if (part === "the visits that add no asset") return;
  const missed = unloaded();
  if (missed.length > 0) {
    const forwarded = await proxied();
    const lines = missed.slice(0, missedReported).map((file) => {
      const trail = trails.get(file);
      const seen =
        trail === undefined
          ? "the page never requested it"
          : `the page requested it ${trail.requests} times: ${trail.events.join("; ")}`;
      const proxy = forwarded.filter((request) => request.path === file);
      const ids = proxy
        .slice(0, assetTrailKept)
        .map(({ id, upstream }) => `${id} to Dispatch ${upstream.toUpperCase()}`);
      return `${file}: ${seen}; the proxy forwarded ${proxy.length} (${ids.join(", ") || "none"})`;
    });
    if (missed.length > missedReported) lines.push(`${missed.length - missedReported} more`);
    const said =
      `${missed.length} scripts and stylesheets of ${dist.dir}/assets had no 200 from ` +
      `${assetsFrom}:\n${lines.join("\n")}`;
    test.info().annotations.push({ description: said, type: "assets not answered 200" });
    console.log(said);
  }
  expect(
    missed,
    `every script and stylesheet of ${dist.dir}/assets was answered 200 by ${assetsFrom}, in the ` +
      "visits without addsNoAsset"
  ).toEqual([]);
}

const walkTimeout = 300_000;

for (const [pageProcess, assetProcess] of [
  ["a", "b"],
  ["b", "a"],
] as const) {
  for (const part of walkParts) {
    // SLOW(>=2s): a walk of about half the visits, one page load each, waiting on its own content.
    agentStreamTest(
      `${part} render with their page from Dispatch ${pageProcess.toUpperCase()} and each asset from Dispatch ${assetProcess.toUpperCase()}`,
      async ({ answerAgent, browser }) => {
        test.setTimeout(walkTimeout);
        await walk(browser, pageProcess, assetProcess, part, answerAgent);
      }
    );
  }
}

test("Done lists a done issue from either Dispatch build while both serve", async ({ browser }) => {
  await createProject({ key: "CLOSED", name: "Closed work" });
  const issue = await createIssue({
    project: "CLOSED",
    title: "An issue from the shared database",
  });
  await patchIssue(issue.key, { status: "done" });
  const context = await browser.newContext();
  try {
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    await signIn(context, "alice");
    const page = await context.newPage();
    const newParts: string[] = [];
    page.on("request", (request) => {
      if (/[?&](?:include=plan_facts|sort=-closed_at)/u.test(request.url()))
        newParts.push(request.url());
    });
    const doneList = (url: URL) =>
      url.pathname === "/api/v1/issues" && url.searchParams.get("status") === "done";
    const attribution = responseAttributionHeader.toLowerCase();
    for (const process of ["a", "b"] as const) {
      await page.route(doneList, (route) =>
        route.continue({ headers: { ...route.request().headers(), ...pinnedTo(process) } })
      );
      const answered = page.waitForResponse((response) => doneList(new URL(response.url())));
      const document = await page.goto("/projects/CLOSED/finished");
      expect(JSON.parse(document?.headers()[attribution] ?? "{}")).toMatchObject({ process: "a" });
      const response = await answered;
      expect(response.status()).toBe(200);
      expect(JSON.parse(response.headers()[attribution] ?? "{}")).toMatchObject({ process });
      const table = page.getByRole("table", { exact: true, name: "Done issues table" });
      const link = table.getByRole("link", { exact: true, name: `${issue.key} ${issue.title}` });
      await expect(link).toHaveAttribute("href", `/issues/${issue.key}`);
      await page.unroute(doneList);
    }
    expect(newParts, "a page of two served builds asks neither for what one may lack").toEqual([]);
  } finally {
    await context.close();
  }
});

function buildsAnswer(path: string, serving: string, live: readonly string[]): unknown {
  if (path === "/api/v1/dashboard/builds") return { live, serving };
  return {
    items: live.map((entry) => ({ entry, serving: entry === serving })),
    limit: 50,
    offset: 0,
    total: live.length,
  } satisfies PageOfDashboardBuildV2;
}

async function focusedTab(
  browser: Browser,
  process: DispatchProcess,
  live: readonly string[]
): Promise<Page> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: process }]);
  await signIn(context, "alice");
  const page = await context.newPage();
  const answered = page.waitForResponse((response) =>
    ["/api/v1/dashboard/builds", "/api/v2/dashboard-builds"].includes(
      new URL(response.url()).pathname
    )
  );
  await measuredLoad(page, given.dists[process], process, process, "focused tab", () =>
    page.goto("/")
  );
  await expect(page.locator("#root")).not.toBeEmpty();
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  const response = await answered;
  expect(response.status()).toBe(200);
  expect(await response.json(), "the builds that the page itself was told of").toEqual(
    buildsAnswer(new URL(response.url()).pathname, given.dists[process].entry, live)
  );
  await response.finished();
  await page.evaluate(async () => {
    for (let frame = 0; frame < 3; frame++) {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => setTimeout(resolve, 0));
      await promise;
    }
  });
  return page;
}

test("a tab of build A focused while A and B are both live shows no new-version notice", async ({
  browser,
}) => {
  const { a, b } = given.dists;
  const page = await focusedTab(browser, "a", [...new Set([a.entry, b.entry])].sort());
  try {
    await expect(heading(page, "Inbox")).toBeVisible();
    expect(await page.getByRole("status", { name: "A new version is available" }).count()).toBe(0);
  } finally {
    await page.context().close();
  }
});

test("a tab of build B focused once only build A is live shows the new-version notice", async ({
  browser,
}) => {
  const { a, b } = given.dists;
  for (const entry of [a.entry, b.entry]) {
    expect(entry, "an entry chunk path safe to name in SQL").toMatch(/^\/assets\/[\w.-]+$/);
  }
  const buildOf = (entry: string) =>
    `(select build from dashboard_builds where entry = '${entry}')`;
  const moved = (
    await sql(
      `update server_processes set dashboard_build = ${buildOf(a.entry)}
       where dashboard_build in ${buildOf(b.entry)} returning instance`
    )
  )
    .split("\n")
    .filter((instance) => /^[0-9a-f-]{36}$/.test(instance));
  let page: Page | undefined;
  try {
    expect(moved, "B's registry row").not.toEqual([]);
    page = await focusedTab(browser, "b", [a.entry]);
    const notice = page.getByRole("status", { name: "A new version is available" });
    if (given.verdict.verdict === "one build") {
      await expect(heading(page, "Inbox")).toBeVisible();
      expect(await notice.count()).toBe(0);
    } else {
      await expect(notice).toBeVisible();
    }
  } finally {
    if (moved.length > 0) {
      await sql(
        `update server_processes set dashboard_build = ${buildOf(b.entry)}
         where instance in (${moved.map((instance) => `'${instance}'`).join(", ")})`
      );
    }
    await page?.context().close();
  }
});

interface Served {
  readonly name: string;
  readonly dist: Dist;
}

async function proxied(): Promise<ProxiedRequest[]> {
  return (await (await fetch(new URL("/_proxy/requests", baseUrl))).json()) as ProxiedRequest[];
}

async function pageFrom(target: DispatchProcess): Promise<string> {
  const response = await fetch(new URL("/", baseUrl), { headers: pinnedTo(target) });
  expect(response.status, `GET / from Dispatch ${target.toUpperCase()}`).toBe(200);
  return response.text();
}

async function liveEntries(): Promise<string[]> {
  const read = await sql(
    `select coalesce(b.entry, 'no dashboard build') from server_processes p
     left join dashboard_builds b on b.build = p.dashboard_build
     where p.heartbeat_at > now() - make_interval(secs => ${liveWindowSeconds})`
  );
  return read === "" ? [] : read.split("\n").sort();
}

interface Fetched {
  readonly file: string;
  readonly status: number;
  readonly type: string;
  readonly sha256: string;
}

async function roll(
  browser: Browser,
  served: Record<DispatchProcess, Served>,
  outgoing: DispatchProcess,
  witnesses: readonly string[],
  answerAgent: AnswerAgentStream
): Promise<void> {
  const survivor: DispatchProcess = outgoing === "a" ? "b" : "a";
  const from = served[outgoing];
  const to = served[survivor];
  const direction = `${from.name}→${to.name}`;
  const survivorName = `Dispatch ${survivor.toUpperCase()}`;
  const lazy = lazyFiles(from.dist);
  if (lazy.length === 0) {
    throw new Error(
      `UNKNOWN: ${from.dist.dir} holds no lazy file, so the roll ${direction} has nothing to load`
    );
  }
  const seed = await seedEveryRoute(from.dist, answerAgent);
  const planned = walkOf(seed, from.dist);

  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: outgoing }]);
  await signIn(context, "alice");
  await withEarlierReleaseAnswerCard(context, "alice");
  await asAdministrator(context);
  const page = await context.newPage();
  const watched = watchPage(page, from.dist);
  const entryScript = page.locator('head > script[type="module"][src^="/assets/"]');
  const inboxRow = page.locator(`[data-inbox-row="${seed.inheritedAsk}"]`);
  const releaseInboxList = Promise.withResolvers<void>();
  const heldInboxLists = new Set<Request>();
  let firstHeldInboxListAt: number | undefined;
  let heldInboxListAnswered = false;

  const assetQuietMs = 200;
  const inboxListHoldMs = 2 * assetQuietMs;
  let lastAssetFinishedAt = performance.now();

  const stale = from.name === "A" ? await context.newPage() : undefined;
  const tips = stale ? [await context.newPage(), await context.newPage()] : [];
  let accountRequests = 0;
  const gone = { status: 404, contentType: "text/plain", body: "not found" };
  for (const tab of tips) {
    await tab.route(
      (url) => tooltipPopupChunk.test(url.pathname),
      (route) => route.fulfill(gone)
    );
  }
  await stale?.route(
    (url) => accountActionsChunk.test(url.pathname),
    async (route) => {
      accountRequests++;
      await route.fulfill(gone);
    }
  );

  let stopped = false;
  let walking = false;
  const loaded = { beforeTheStop: new Set<string>(), inTheWalk: new Set<string>() };
  const pending = new Set<Request>();
  const assetsQuietSince = (since: number) =>
    pending.size === 0 && performance.now() - Math.max(since, lastAssetFinishedAt) >= assetQuietMs;
  const assetFinished = (request: Request) => {
    if (pending.delete(request)) lastAssetFinishedAt = performance.now();
  };
  const refused: string[] = [];
  const uncaught: Error[] = [];
  let documents = 0;
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) documents += 1;
    if (isAsset(new URL(request.url()))) pending.add(request);
  });
  page.on("requestfinished", assetFinished);
  page.on("requestfailed", (request) => {
    assetFinished(request);
    const url = new URL(request.url());
    if (stopped && isAsset(url)) {
      refused.push(`${url.pathname} failed: ${request.failure()?.errorText}`);
    }
  });
  page.on("response", (response) => {
    if (heldInboxLists.has(response.request()) && response.status() === 200) {
      heldInboxListAnswered = true;
    }
    const url = new URL(response.url());
    if (!isAsset(url)) return;
    if (!stopped) loaded.beforeTheStop.add(url.pathname);
    else if (walking) loaded.inTheWalk.add(url.pathname);
    if (stopped && response.status() >= 400) {
      refused.push(`${url.pathname} answered ${response.status()}`);
    }
  });
  page.on("pageerror", (error) => uncaught.push(error));

  try {
    if (outgoing === "a") {
      await page.route(new URL("/api/v2/me/inbox", baseUrl).href, async (route) => {
        const request = route.request();
        if (request.method() === "GET") {
          firstHeldInboxListAt ??= performance.now();
          heldInboxLists.add(request);
          await releaseInboxList.promise;
        }
        await route.fallback();
      });
    }
    await measuredLoad(page, from.dist, outgoing, outgoing, `${direction} outgoing tab`, () =>
      page.goto("/")
    );
    await expect(heading(page, "Inbox")).toBeVisible();
    const entry = await entryScript.getAttribute("src");
    expect(entry, `the tab runs ${from.name}'s page`).toBe(from.dist.entry);
    if (outgoing === "a") {
      await expect
        .poll(
          () =>
            firstHeldInboxListAt !== undefined &&
            performance.now() - firstHeldInboxListAt >= inboxListHoldMs &&
            assetsQuietSince(firstHeldInboxListAt),
          { message: "the Inbox shell is asset-quiet while its initial list request is held" }
        )
        .toBe(true);
      await expect(inboxRow, "the seeded Inbox row is absent while the list is held").toHaveCount(
        0
      );
      releaseInboxList.resolve();
    }
    await expect(inboxRow, "the outgoing tab draws its seeded Inbox row").toBeVisible();
    if (outgoing === "a") {
      expect(
        heldInboxListAnswered,
        "the held Inbox list answered 200 before asset quiescence"
      ).toBe(true);
    }
    const inboxReadyAt = performance.now();
    await expect
      .poll(() => assetsQuietSince(inboxReadyAt), {
        message: "the first load's assets have all arrived after the Inbox row drew",
      })
      .toBe(true);

    if (stale) {
      for (const tab of tips) {
        await tab.goto("/");
        await expect(heading(tab, "Inbox")).toBeVisible();
        await expect(tab.locator('head > script[type="module"][src^="/assets/"]')).toHaveAttribute(
          "src",
          from.dist.entry
        );
      }
      await stale.goto("/");
      await expect(heading(stale, "Inbox")).toBeVisible();
      await expect(stale.locator('head > script[type="module"][src^="/assets/"]')).toHaveAttribute(
        "src",
        from.dist.entry
      );
    }
    const registry = { timeout: 2 * liveWindowSeconds * 1000 };
    await expect
      .poll(liveEntries, { ...registry, message: "both processes are live before the stop" })
      .toEqual([from.dist.entry, to.dist.entry].sort());
    stopped = true;
    await stopProcess(outgoing);
    const mark = (await proxied()).length;
    await expect
      .poll(liveEntries, { ...registry, message: `only ${survivorName} is live after the stop` })
      .toEqual([to.dist.entry]);
    expect(await pageFrom(survivor), `${survivorName} serves ${to.name}'s page`).toContain(
      `src="${to.dist.entry}"`
    );

    const survivorContext = await browser.newContext();
    try {
      await survivorContext.addCookies([{ name: processPinCookie, url: baseUrl, value: survivor }]);
      await signIn(survivorContext, "alice");
      const survivorPage = await survivorContext.newPage();
      await measuredLoad(
        survivorPage,
        to.dist,
        survivor,
        survivor,
        `${direction} survivor tab`,
        () => survivorPage.goto("/")
      );
    } finally {
      await survivorContext.close();
    }
    expect(
      (await fetch(new URL("/healthz", baseUrl), { headers: pinnedTo(survivor) })).status,
      `${survivorName} answers /healthz`
    ).toBe(200);

    const fetched = await page.evaluate(async (files) => {
      const answers: Fetched[] = [];
      for (const file of files) {
        const response = await fetch(file, { cache: "no-store" });
        const digest = await crypto.subtle.digest("SHA-256", await response.arrayBuffer());
        answers.push({
          file,
          sha256: Array.from(new Uint8Array(digest), (byte) =>
            byte.toString(16).padStart(2, "0")
          ).join(""),
          status: response.status,
          type: response.headers.get("content-type") ?? "",
        });
      }
      return answers;
    }, lazy);
    const wrong = fetched.flatMap(({ file, sha256, status, type }) => {
      const kind = file.endsWith(".css") ? "text/css" : "text/javascript";
      const problems = [
        ...(status === 200 ? [] : [`answered ${status}`]),
        ...(type === kind || type.startsWith(`${kind};`) ? [] : [`is typed ${type || "nothing"}`]),
        ...(sha256 === from.dist.files.get(file) ? [] : [`holds other bytes than ${from.name}'s`]),
      ];
      return problems.length === 0 ? [] : [`${file} ${problems.join(", ")}`];
    });
    expect(
      wrong,
      `every lazy file of ${from.name} answered 200 by ${survivorName}, typed, with its own bytes`
    ).toEqual([]);
    const log = (await proxied()).slice(mark);
    expect(
      lazy.filter((file) => {
        const answers = log.filter((request) => request.path === file);
        return answers.length === 0 || answers.some((request) => request.upstream !== survivor);
      }),
      `/_proxy/requests names ${survivorName} for every lazy file of ${from.name}`
    ).toEqual([]);
    const said =
      `${direction}: ${lazy.length} lazy files of ${from.name} answered 200 by ${survivorName} ` +
      `with ${from.name}'s bytes; witnesses ${witnesses.length}: ${witnesses.join(", ") || "none"}`;
    test.info().annotations.push({ description: said, type: `${direction} witnesses` });
    console.log(said);

    walking = true;
    const failures: { readonly url: string; readonly problems: readonly string[] }[] = [];
    const excused: ExcusedVisit[] = [];
    for (const visit of planned) {
      const before = { refused: refused.length, uncaught: uncaught.length };
      const opened = await openVisit(page, visit, watched, {
        broken: () => refused.length > before.refused,
        go: async () => {
          if (visit.outline) {
            await page.evaluate(() =>
              window.localStorage.setItem("dispatch.issue.page:alice", "outline")
            );
          }
          await navigateInApp(page, visit.url);
        },
        settled: () => (refused.length > before.refused ? true : undefined),
      });
      const { reads } = opened;
      const problems = [...opened.problems, ...refused.slice(before.refused)];
      const thrown = uncaughtBeside(reads, uncaught.slice(before.uncaught));
      if (problems.length > 0 || (reads.ended.length > 0 && thrown.length > 0)) {
        failures.push({ problems: [...problems, ...thrown], url: visit.url });
      } else if (reads.ended.length > 0) excused.push(excusedVisit(visit.url, reads));
    }
    sayExcused(`${direction}, page of ${from.name}`, excused);
    if (excused[0] !== undefined) {
      await navigateInApp(page, excused[0].url);
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect
        .soft(
          page.getByRole("status", { name: "A new version is available" }),
          "a page whose route has ended offers the newer build"
        )
        .toBeVisible();
    }
    expect
      .soft(failures, `every visit renders in the tab of ${from.name} after the roll to ${to.name}`)
      .toEqual([]);
    expect
      .soft(refused, "no asset request after the stop failed or answered 400 or more")
      .toEqual([]);
    expect(documents, "the tab made one document request in all: nothing reloaded it").toBe(1);
    expect(await entryScript.getAttribute("src"), `the tab still runs ${from.name}'s page`).toBe(
      entry
    );
    const walked =
      `${direction}: the tab loaded ${loaded.beforeTheStop.size} asset files before the stop and ` +
      `${loaded.inTheWalk.size} in its walk of ${planned.length} visits after it, ` +
      `${lazy.filter((file) => loaded.inTheWalk.has(file)).length} of them lazy files of ${from.name}`;
    test.info().annotations.push({ description: walked, type: `${direction} walk` });
    console.log(walked);
    if (stale) {
      const outcomes = await Promise.allSettled(
        tips.map(async (tab, index) => {
          const input = index === 0 ? "keyboard" : "pointer";
          const reloads = await recordTabReloads(tab, [3, 2, 1]);
          const failed = tab.waitForResponse((res) =>
            tooltipPopupChunk.test(new URL(res.url()).pathname)
          );
          const search = tab.getByRole("button", { name: "Search", exact: true });
          if (input === "keyboard") {
            await tab.getByRole("button", { name: "Dispatch", exact: true }).press("Tab");
          } else {
            await search.hover();
          }
          const response = await failed;
          expect(response.status()).toBe(404);
          await tab.evaluate(async (url) => {
            await import(url).catch(() => undefined);
            await new Promise<void>((done) =>
              requestAnimationFrame(() => requestAnimationFrame(() => done()))
            );
          }, response.url());
          await expect.soft(search, `${input} keeps Search available`).toBeVisible();
          if (!(await search.isVisible())) return;
          if (input === "keyboard") await expect.soft(search).toBeFocused();
          await expect(tab.getByRole("tooltip")).toHaveCount(0);
          expect(await search.getAttribute("aria-describedby")).toBeNull();
          await tab.keyboard.press("Escape");
          await expect(heading(tab, "Inbox")).toBeVisible();
          expect(await tabReloads(tab)).toEqual(reloads);
          await tab
            .getByRole("navigation", { name: "Navigation" })
            .getByRole("link", { name: /^Agents/ })
            .click();
          await expect(tab).toHaveURL(/\/agents$/);
        })
      );
      expect.soft(outcomes.filter((result) => result.status === "rejected")).toEqual([]);
      const spent = await recordTabReloads(stale, [3, 2, 1]);
      expect(accountRequests, "the menu's code asked for before its first press").toBe(0);
      const missing = stale.waitForResponse((response) =>
        accountActionsChunk.test(new URL(response.url()).pathname)
      );
      await stale.getByRole("button", { name: "Dispatch", exact: true }).press("Enter");
      expect((await missing).status()).toBe(404);
      const signOut = stale.getByRole("button", { name: "Sign out", exact: true });
      await expect(signOut).toBeVisible();
      await expect(stale.getByRole("link", { name: "alice", exact: true })).toBeFocused();
      await expect(heading(stale, "Inbox")).toBeVisible();
      expect(await tabReloads(stale)).toEqual(spent);
      expect(accountRequests).toBe(1);
      await signOut.press("Enter");
      await expect(stale.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    }
  } finally {
    releaseInboxList.resolve();
    await context.close();
  }
}

// SLOW(>=2s): a stop and a start of one Dispatch process, every lazy file of a build fetched, and
agentStreamTest(
  "a tab of build A loads each of its lazy files from build B after a roll that stopped every process of A",
  async ({ answerAgent, browser }) => {
    test.setTimeout(walkTimeout);
    try {
      await roll(
        browser,
        { a: { dist: given.dists.a, name: "A" }, b: { dist: given.dists.b, name: "B" } },
        "a",
        given.verdict.aToB,
        answerAgent
      );
    } finally {
      await startProcess("a");
    }
  }
);

// SLOW(>=2s): a stop and a start of one Dispatch process, every lazy file of a build fetched, and
agentStreamTest(
  "a tab of build B loads each of its lazy files from build A after a roll that stopped every process of B",
  async ({ answerAgent, browser }) => {
    test.setTimeout(walkTimeout);
    try {
      await roll(
        browser,
        { a: { dist: given.dists.a, name: "A" }, b: { dist: given.dists.b, name: "B" } },
        "b",
        given.verdict.bToA,
        answerAgent
      );
    } finally {
      await startProcess("b");
    }
  }
);

test("a missing asset answers 404 with a JSON body from each build's process, never HTML", async ({
  page,
}) => {
  const missing = "/assets/index-missing.js";
  for (const target of ["a", "b"] as const) {
    const from = `GET ${missing} from Dispatch ${target.toUpperCase()}`;
    await page.setExtraHTTPHeaders(pinnedTo(target));
    const response = await page.goto(missing);
    if (response === null) throw new Error(`${from} made no request`);
    const body = await response.text();
    expect(response.status(), from).toBe(404);
    expect(response.headers()["content-type"], from).toMatch(/^application\/json/);
    expect(body.trimStart().startsWith("<"), `${from} answered markup: ${body}`).toBe(false);
    expect(JSON.parse(body), from).toMatchObject({ code: "STATIC_NOT_FOUND" });
  }
  expect(
    (await proxied())
      .filter((request) => request.path === missing)
      .map((request) => request.upstream),
    "each process answered the request pinned to it"
  ).toEqual(["a", "b"]);
});

const retentionBuildVariable = "DISPATCH_E2E_RETENTION_BUILD";

const packageDirectory = fileURLToPath(new URL("..", import.meta.url));

const retentionToolTimeout = 60 * 60_000;

const toolStderrKept = 20_000;

type ToolRun = { readonly stdout: string; readonly stderr: string } & (
  | { readonly dir: string }
  | { readonly failure: string }
);

async function runRetentionTool(out: string): Promise<ToolRun> {
  const command = "bun e2e/tools/retention-pair.ts";
  const tool = spawn(
    "bun",
    ["e2e/tools/retention-pair.ts", "--a", webDists.a, "--b", webDists.b, "--out", out],
    { cwd: packageDirectory, detached: true, stdio: ["ignore", "pipe", "pipe"] }
  );
  let stdout = "";
  let stderr = "";
  tool.stdout.setEncoding("utf8").on("data", (chunk: string) => {
    stdout += chunk;
  });
  tool.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    process.stderr.write(chunk);
    stderr = (stderr + chunk).slice(-toolStderrKept);
  });
  const stopTool = () => {
    try {
      if (tool.pid !== undefined) process.kill(-tool.pid, "SIGKILL");
    } catch {}
  };
  let timedOut = false;
  const deadline = setTimeout(() => {
    timedOut = true;
    stopTool();
  }, retentionToolTimeout);
  process.once("exit", stopTool);
  let failure: string | undefined;
  try {
    const [code, signal] = (await once(tool, "close")) as [number | null, NodeJS.Signals | null];
    if (timedOut) {
      failure = `${command} ran past its ${retentionToolTimeout / 60_000} minutes and was stopped`;
    } else if (code !== 0) {
      failure = `${command} ${signal === null ? `exited ${code}` : `was killed by ${signal}`}`;
    }
  } catch (error) {
    failure = `${command} did not start: ${error instanceof Error ? error.message : String(error)}`;
  } finally {
    clearTimeout(deadline);
    process.off("exit", stopTool);
  }
  if (failure !== undefined) return { failure, stderr, stdout };
  const last = stdout.replace(/\n$/, "").split("\n").at(-1) ?? "";
  if (!isAbsolute(last)) {
    return {
      failure: `${command} took no retention build, though the given pair needs one; its last line is ${JSON.stringify(last)}`,
      stderr,
      stdout,
    };
  }
  return { dir: last, stderr, stdout };
}

interface RetentionPair {
  readonly dir: string;
  readonly dist: Dist;
  readonly verdict: PairVerdict;
}

test.describe(() => {
  let retention: RetentionPair | { readonly unknown: string } | undefined;
  let out: string | undefined;

  test.beforeAll(async () => {
    if (!given.verdict.needsRetention) return;
    test.setTimeout(retentionToolTimeout + 60_000);
    let dir = process.env[retentionBuildVariable] ?? "";
    let output = `${retentionBuildVariable} names ${dir}`;
    if (dir === "") {
      out = mkdtempSync(join(tmpdir(), "dispatch-retention-"));
      const ran = await runRetentionTool(out);
      output =
        `the tool's stdout:\n${ran.stdout}\n` +
        `the tool's stderr, at most its last ${toolStderrKept} characters:\n${ran.stderr}`;
      if ("failure" in ran) {
        retention = { unknown: `UNKNOWN: ${ran.failure}.\n${output}` };
        return;
      }
      console.log(ran.stdout);
      dir = ran.dir;
    }
    dir = resolve(dir);
    const web = join(dir, "web");
    let dist: Dist;
    let commit: string | undefined;
    try {
      dist = readDist(web);
      commit = distCommit(web);
    } catch (error) {
      const why = error instanceof Error ? error.message : String(error);
      retention = {
        unknown: `UNKNOWN: the retention build ${dir} is unreadable: ${why}.\n${output}`,
      };
      return;
    }
    const verdict = pairVerdict(given.dists.a, dist);
    const line =
      `retention pair: R ${dist.entry} (${commit ?? "provenance unknown"}) in ${dir}; ` +
      `${witnessCount("A→R", verdict.aToB)}, ${witnessCount("R→A", verdict.bToA)}`;
    if (verdict.needsRetention) {
      retention = { unknown: `UNKNOWN: ${line}, so it lacks a witness.\n${output}` };
      return;
    }
    retention = { dir, dist, verdict };
    test.info().annotations.push({ description: line, type: "the retention pair" });
    console.log(line);
  });

  test.afterAll(() => {
    if (out !== undefined) rmSync(out, { force: true, recursive: true });
  });

  async function rollBesideRetention(
    browser: Browser,
    outgoing: DispatchProcess,
    answerAgent: AnswerAgentStream
  ): Promise<void> {
    test.skip(
      !given.verdict.needsRetention,
      `${given.line}: the given pair holds witnesses both ways, so its own roll rows show both`
    );
    test.setTimeout(walkTimeout);
    if (retention === undefined || "unknown" in retention) {
      throw new Error(retention?.unknown ?? "UNKNOWN: the retention pair was never read");
    }
    const pair = retention;
    try {
      await startProcess("b", { webDist: join(pair.dir, "web") });
      expect(await pageFrom("b"), "Dispatch B serves R's page").toContain(
        `src="${pair.dist.entry}"`
      );
      await roll(
        browser,
        { a: { dist: given.dists.a, name: "A" }, b: { dist: pair.dist, name: "R" } },
        outgoing,
        outgoing === "a" ? pair.verdict.aToB : pair.verdict.bToA,
        answerAgent
      );
    } finally {
      await restoreProcesses();
    }
  }

  // SLOW(>=2s): Dispatch B started again on R, a stop and a start of one Dispatch process, every
  agentStreamTest(
    "a tab of build A loads each of its lazy files from the retention build R after a roll that stopped every process of A, beside the retention pair",
    async ({ answerAgent, browser }) => {
      await rollBesideRetention(browser, "a", answerAgent);
    }
  );

  // SLOW(>=2s): Dispatch B started again on R, a stop and a start of one Dispatch process, every
  agentStreamTest(
    "a tab of the retention build R loads each of its lazy files from build A after a roll that stopped every process of R, beside the retention pair",
    async ({ answerAgent, browser }) => {
      await rollBesideRetention(browser, "b", answerAgent);
    }
  );
});
