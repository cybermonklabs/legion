/** Opens a route state of `e2e/review-routes.ts` for a row of the scan (`e2e/accessibility.e2e.ts`)
 *  or of the focus walk: the entry's and the state's data written through the server's
 *  interfaces, the page loaded and settled, then the state opened and its witness held, with
 *  the focus inside it where the state says its popup closes when the focus leaves.
 *
 *  The settle of the page and the readiness of the state stay apart: a modal or a folded band
 *  can hide a locator of the entry's `ready`, so `waitForRouteSettled` runs only before the state
 *  opens, and the state's own witness (`opened`) says it is open after.
 *
 *  It also implements `ReviewWrites`, using the same API, registry and scripted-model helpers
 *  as the browser specs. `e2e/review-routes.ts` imports none of their values, which keeps that
 *  module fit for the container that carries no `psql` and for the bun test that imports it. */
import { type FakeSession, setInterests, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  editArtifact,
  followAsk,
  getAsk,
  getIssue,
  getIssueArtifactText,
  listIssueArtifacts,
  listIssueAsks,
  listIssues,
  listMyDefinitions,
  patchIssue,
  publishAgentStreamFrame,
  putArchitectureSource,
  replyToMessageDelivery,
  requestApproval,
  rewriteAsk,
  syncArchitectureSource,
  uploadAgentPicture,
  uploadIssueFile,
} from "./api";
import { defineRule, framesTo, keptRewrite, rewriteRule } from "./ask-card";
import { seedFakeGithub } from "./fake-github-helpers";
import { setModelRules } from "./fake-model-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  listedRequests,
  REVIEW_AGENT_PICTURE,
  REVIEW_AGENT_PICTURE_SLUG,
  REVIEW_AGENT_REPLY,
  REVIEW_AGENT_SESSION,
  REVIEW_ARCHITECTURE_MODEL,
  REVIEW_ARCHITECTURE_REPO,
  REVIEW_REWRITE_QUESTION,
  REVIEW_UNATTACHED_TITLE,
  type ReviewSeed,
  type ReviewWrites,
  type ScannedRouteState,
  waitForRouteSettled,
} from "./review-routes";
import { sessionIds } from "./session-ids";
import { expect, type Page } from "./test";
import { asWorkspaceSession, reviewSessions } from "./workspace";

/** The session a state's watcher and follower is: one the corpus registers, live, with no
 *  claim, ask or follow of its own on the seeded issue. */
const WATCHER = sessionIds.observer;

/** The session `prepareAgentLive` and `prepareAgentArtifact` add to the corpus's registry. No
 *  `last_seen`, which the fake Envoy answers as "live now" on every read. */
const reviewAgent: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/review",
  machine_id: "build-host",
  roles: [],
  session_id: REVIEW_AGENT_SESSION,
  title: "Review agent",
};

/** The writes a state may ask of the server, each through the server's interfaces. */
export const reviewWrites: ReviewWrites = {
  anotherBuildLive: async (page) => {
    await page.route("**/api/v1/dashboard/builds", (route) =>
      route.fulfill({
        json: { live: ["/assets/index-next.js"], serving: "/assets/index-next.js" },
      })
    );
  },

  askAboveTheCorpus: async (question) => {
    const issue = await createIssue({ project: "CORE", title: "Meridian" });
    await patchIssue(issue.key, { priority: 0 });
    const ask = await createAsk(issue.key, { question }, asWorkspaceSession(sessionIds.planner));
    return { askId: ask.id };
  },

  askFollower: async (seed) => {
    const asks = await listIssueAsks(seed.issue);
    const marginAsk = asks.find((ask) => ask.question.startsWith("Which sign-in path?"));
    if (marginAsk === undefined) {
      throw new Error(`askFollower: ${seed.issue} holds no ask "Which sign-in path?"`);
    }
    await followAsk(marginAsk.id, WATCHER, { id: WATCHER, kind: "session" });
  },

  prepareAskDefinition: async (words, meaning, link) => {
    await setModelRules([defineRule(words, meaning, [link])]);
  },

  finishAskDefinition: async (id) => {
    const definition = ((await listMyDefinitions()).items ?? []).find((item) => item.id === id);
    if (definition === undefined) throw new Error(`finishAskDefinition: no definition ${id}`);
    if (definition.agent.state === "waiting" && definition.agent.session !== undefined) {
      await replyToMessageDelivery(
        id,
        { attempt: 1, body: "These words name the subject of the question I asked." },
        { id: definition.agent.session, kind: "session" }
      );
    }
  },

  prepareAskRewrite: async (askId) => {
    let original = "";
    let rewritten = "";
    const text = await keptRewrite(askId, (question) => {
      original = question;
      rewritten = question.endsWith("?")
        ? `${question.slice(0, -1)} for this review?`
        : `${question}\n\nFor this review.`;
      return rewritten;
    });
    await setModelRules([rewriteRule(text)]);
    return { original, rewritten };
  },

  finishAskRewrite: async (askId) => {
    let replied = false;
    await expect
      .poll(
        async () => {
          const { ask } = await getAsk(askId);
          if (ask.rewrite?.state === "rewriting" && ask.author.kind === "session" && !replied) {
            const question = (await framesTo(ask.author.id)).find(
              (frame) => frame.actor.kind === "system" && frame.body.includes(ask.question)
            );
            if (question !== undefined) {
              await replyToMessageDelivery(
                question.id,
                { attempt: 1, body: "Keep the options and clarify the question for this review." },
                ask.author
              );
              replied = true;
            }
          }
          return ask.rewrite?.state;
        },
        { message: `the rewrite of ${askId} succeeds`, timeout: 20_000 }
      )
      .toBe("rewritten");
  },

  rewrittenAnswer: async (seed) => {
    // An answered ask has no Rewrite action. Prepare its earlier successful rewrite through
    // the same API, then answer it; only states reading that earlier rewrite get the extra record.
    const ask = await createAsk(seed.issue, { question: REVIEW_REWRITE_QUESTION });
    await reviewWrites.prepareAskRewrite(ask.id);
    await rewriteAsk(ask.id);
    await reviewWrites.finishAskRewrite(ask.id);
    const current = (await getAsk(ask.id)).ask;
    await answerAsk(ask.id, {
      expected_edited_at: current.edited_at ?? null,
      text: "Use the production sign-in pool.",
    });
  },

  commentThread: async (seed) => {
    const root = await createComment(
      seed.issue,
      { body: "Reviewing the route table." },
      asWorkspaceSession(sessionIds.reviewer)
    );
    await createComment(seed.issue, {
      body: "Thanks - every route of the router is in it now.",
      reply_to: root.id,
    });
  },

  documentWatcher: async (seed) => {
    await setInterests([
      {
        session_id: WATCHER,
        topics: [`notifications.dispatch.document.${seed.project}.${seed.projectDocumentSlug}.>`],
      },
    ]);
  },

  epics: async () => {
    const source = await createIssue({ project: "CORE", title: "Source epic" });
    const target = await createIssue({ project: "CORE", title: "Target epic" });
    await patchIssue(source.key, { labels: ["epic"] });
    await patchIssue(target.key, { labels: ["epic"] });
    await createIssue({ parent: source.key, project: "CORE", title: "Open child" });
  },

  handoff: async (seed) => {
    await createHandoff(
      seed.issue,
      "implement",
      {
        issue: seed.issue,
        phase: "implement",
        proof: [
          { claim: "unit tests pass", command: "bun run test" },
          { claim: "types check", command: "bun run typecheck" },
        ],
        schemaVersion: 1,
        summary: "First pass",
        verified: true,
      },
      asWorkspaceSession(sessionIds.planner).actor
    );
  },

  issueWatcher: async (seed) => {
    await setInterests([
      { session_id: WATCHER, topics: [`notifications.dispatch.issue.${seed.issue}.>`] },
    ]);
  },

  marginComment: async (seed) => {
    await createComment(seed.issue, {
      anchor: { artifact: "spec", quote: "a seeded corpus" },
      body: "About the corpus",
    });
  },

  prepareAgentArtifact: async () => {
    await setLiveSessions([...reviewSessions, reviewAgent]);
    const slug = await uploadAgentPicture(REVIEW_AGENT_SESSION, REVIEW_AGENT_PICTURE);
    if (slug !== REVIEW_AGENT_PICTURE_SLUG) {
      throw new Error(
        `prepareAgentArtifact: ${REVIEW_AGENT_PICTURE} landed at ${slug}, not at ` +
          `${REVIEW_AGENT_PICTURE_SLUG}, which the agent-artifact entry opens`
      );
    }
  },

  prepareAgentLive: async () => {
    await setLiveSessions([...reviewSessions, reviewAgent]);
    // One replay with past times and no frame after it, so the conversation does not change
    // while the page is read: a turn with a tool call, its result, and how full the window is,
    // which draws the context ring (as `e2e/agent-live-layout.e2e.ts`'s `replayOf` and
    // `e2e/agent-view.e2e.ts`'s replay write them).
    await publishAgentStreamFrame(
      REVIEW_AGENT_SESSION,
      {
        frames: [
          {
            kind: "message",
            message: {
              at: 1_000,
              id: "u1000",
              parts: [{ text: "Read the route table.", type: "text" }],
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
                { text: REVIEW_AGENT_REPLY, type: "text" },
                {
                  argsText: '{\n  "path": "e2e/review-routes.ts"\n}',
                  toolCallId: "review-read",
                  toolName: "read",
                  type: "tool-call",
                },
              ],
              role: "assistant",
              streaming: false,
            },
            seq: 2,
            v: 1,
          },
          {
            kind: "tool-result",
            // `toolName` too: the live view drops a result frame that names no tool
            // (`isRenderableFrame`, `web/src/features/agent-view/conversation.ts`), and the call
            // would then read "running…" for ever.
            result: {
              at: 2_500,
              isError: false,
              output: "export const reviewRoutes = [];",
              toolCallId: "review-read",
              toolName: "read",
            },
            seq: 3,
            v: 1,
          },
          { contextWindow: 200_000, kind: "context", seq: 4, tokens: 68_000, v: 1 },
        ],
        session_id: REVIEW_AGENT_SESSION,
        v: 1,
      },
      "replay"
    );
  },

  prepareArchitecture: async () => {
    await seedFakeGithub({
      [REVIEW_ARCHITECTURE_REPO]: {
        contents: "read",
        files: REVIEW_ARCHITECTURE_MODEL,
        installation_id: 7681,
      },
    });
    await putArchitectureSource("CORE", { branch: "main", repo: REVIEW_ARCHITECTURE_REPO });
    const source = await syncArchitectureSource("CORE", REVIEW_ARCHITECTURE_REPO);
    if (source.last_error !== null) {
      throw new Error(`prepareArchitecture: the source did not import: ${source.last_error}`);
    }
    // The corpus's root issues on Web but one, which the Unassigned list draws; a child
    // inherits its parent's component, as `e2e/architecture.e2e.ts`'s child does.
    const roots = (await listIssues("CORE")).filter(
      (issue) => issue.parent === null && issue.title !== REVIEW_UNATTACHED_TITLE
    );
    for (const issue of roots) {
      await patchIssue(issue.key, { components: { ids: ["web"], mode: "explicit" } });
    }
  },

  requestSpecApproval: async (issueKey) => {
    const spec = (await getIssue(issueKey)).primary_artifact_id;
    if (spec === null || spec === undefined) {
      throw new Error(`requestSpecApproval: ${issueKey} has no primary document`);
    }
    await requestApproval(spec, {}, asWorkspaceSession(sessionIds.planner));
  },

  secondArtifactVersion: async (seed) => {
    const artifact = (await listIssueArtifacts(seed.issue)).find(
      (listed) => listed.slug === seed.issueArtifactSlug
    );
    if (artifact === undefined) {
      throw new Error(`secondArtifactVersion: ${seed.issue} holds no ${seed.issueArtifactSlug}`);
    }
    await editArtifact(
      artifact.id,
      {
        ops: [
          {
            find: "A page is read once it is drawn, never as a loading skeleton.",
            op: "replace",
            with: "A page is read once it has settled, never as a loading skeleton.",
          },
        ],
        summary: "Settled, not drawn",
      },
      { as: "agent" }
    );
  },

  specPicture: async (seed) => {
    await uploadIssueFile(seed.issue, {
      bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
      contentType: "image/png",
      name: "shot.png",
    });
    const line = `![shot.png](dispatch://${seed.issue}/artifact/shot-png)`;
    const spec = (await getIssue(seed.issue)).primary_artifact_id ?? "";
    await editArtifact(
      spec,
      { ops: [{ after: "end", markdown: line, op: "insert" }] },
      asWorkspaceSession(sessionIds.planner)
    );
    // The edit answers before the document service settles the version the page reads.
    await expect
      .poll(async () => (await getIssueArtifactText(seed.issue, "spec")).markdown, {
        message: "the spec holds the picture's line",
      })
      .toContain(line);
  },
};

/** The style that turns transitions off. `styles.css` eases `color`, `background-color` and
 *  `border-color` over 150ms on every button and link, and axe's `color-contrast` rule reads
 *  `getComputedStyle`, so a scan that starts right after a scheme switch reads colours part-way
 *  through the ease: a real dark-mode contrast regression passes on one run and a false serious
 *  finding appears on the next. Measured on `issue-spec`, the page's colours keep moving for
 *  ~150ms after the switch while `waitForRouteSettled` returns in 60-140ms, so the scan lands
 *  inside the ease; with this sheet the first frame after a switch already holds the settled
 *  colours. It is the same answer the visual layer gets from `toHaveScreenshot`'s own
 *  `animations: "disabled"` (`e2e/visual.e2e.ts`). Waiting for `document.getAnimations()` to
 *  empty is not used: it pays the full ease on every scheme of every route, and it never empties
 *  on a page holding an `animate-pulse` skeleton, which runs forever. `e2e/theme.e2e.ts` polls
 *  the one colour it asserts, which a scan of every colour on the page cannot do. */
const TRANSITIONS_OFF = "*, *::before, *::after { transition: none !important; }";

/** Loads `item`'s page on `page` against `seed`'s corpus and opens its state: the entry's
 *  `prepare`, then the state's, the page loaded with transitions off and settled, then the
 *  state's `open` and its witness (`holdRouteState`). A state's `open` presses its `trigger`
 *  through `pressTrigger` (`e2e/review-routes.ts`), which reads the trigger's
 *  `aria-haspopup="dialog"` before the press. */
export async function openRouteState(
  page: Page,
  item: ScannedRouteState,
  seed: ReviewSeed
): Promise<void> {
  const { route, state } = item;
  await route.prepare?.(reviewWrites, seed);
  await state?.prepare?.(reviewWrites, seed);
  await page.goto(route.path(seed));
  await page.addStyleTag({ content: TRANSITIONS_OFF });
  await waitForRouteSettled(page, route, listedRequests(page));
  if (state === undefined) return;
  await state.open(page, { seed, writes: reviewWrites });
  await holdRouteState(page, item);
}

/** Holds `item` open before a scan in another scheme: a settled page settled again, and a
 *  state's witness visible and, where the state carries `focusInWitness`, the focus inside that
 *  witness, which fails the row before any scan, naming the state. */
export async function holdRouteState(page: Page, item: ScannedRouteState): Promise<void> {
  const { route, state } = item;
  if (state === undefined) {
    await waitForRouteSettled(page, route, listedRequests(page));
    return;
  }
  const witness = state.opened(page);
  await expect(witness, `${item.key}: the state is open`).toBeVisible();
  if (state.focusInWitness === true) {
    await expect
      .poll(() => witness.evaluate((element) => element.contains(document.activeElement)), {
        message: `${item.key}: the focus is inside the state's witness`,
      })
      .toBe(true);
  }
}
