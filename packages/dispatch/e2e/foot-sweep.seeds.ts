import {
  type FakeSession,
  listedSession,
  seedUnreadReply,
  setInterests,
  setLiveSessions,
  setSessionLive,
} from "./agents";
import {
  createAsk,
  createIssue,
  createMessage,
  createProject,
  queueIssue,
  requestApproval,
  seedAgentStreamConversations,
} from "./api";
import { expectTimeout } from "./expect-timeout";
import { seedFillers, seedRefusedMove, seedRefusedMoves } from "./foot-floats";
import { seedApprovalPlace } from "./inbox-pane-scroll";
import type { BlockSeed } from "./reset";
import type { ReviewSeed } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { reviewSessions } from "./workspace";

const QUEUE_HEAD_TITLE = "Seed the local corpus";
const REFUSED_TITLE = "Snooze an Inbox row until tomorrow";

// The review corpus, with the video issue only where includeVideo asks for it, as the foot sweep's
// row that holds issueFileVideoRoute does: the parameter keys its own block.
export function reviewCorpus(
  includeVideo: boolean
): BlockSeed<{ readonly review: ReviewSeed; readonly refused: string }> {
  return {
    fakes: () => setLiveSessions(reviewSessions),
    name: "foot-sweep review corpus",
    params: { includeVideo },
    run: async (api) => {
      const review = await seedReviewRoutes({ boundMs: expectTimeout, includeVideo });
      const issues = await api.listIssues("CORE");
      const queue = async (title: string) => {
        const issue = issues.find((one) => one.title === title);
        if (issue === undefined) throw new Error(`The review corpus holds no "${title}"`);
        return queueIssue(issue.key);
      };
      await queue(QUEUE_HEAD_TITLE);
      return { refused: (await queue(REFUSED_TITLE)).key, review };
    },
  };
}

const agent = {
  actor: { id: "e2e-foot-sweep", kind: "session" as const },
  as: "agent" as const,
};

export const MARGIN_WORDS = [
  "alpha",
  "bravo",
  "charlie",
  "delta",
  "echo",
  "foxtrot",
  "golf",
  "hotel",
  "india",
  "juliet",
  "kilo",
  "lima",
];

async function seedMarginIssue(): Promise<string> {
  const issue = await createIssue({
    project: "CORE",
    spec: `${MARGIN_WORDS.map(
      (word) => `The ${word} part holds one line of the review, long enough to wrap on a phone.`
    ).join("\n\n")}\n`,
    title: "Margin review",
  });
  for (const word of MARGIN_WORDS) {
    await createAsk(
      issue.key,
      {
        anchor: { artifact: "spec", quote: word },
        options: [{ label: "Keep" }, { label: "Drop" }],
        question: `Keep ${word}?`,
      },
      agent
    );
  }
  return issue.key;
}

export const marginSeed: BlockSeed<{ readonly refused: string; readonly reviewed: string }> = {
  name: "foot-sweep margin issue",
  params: {},
  run: async () => {
    const refused = await seedRefusedMove();
    return { refused: refused.key, reviewed: await seedMarginIssue() };
  },
};

export const CONVERSATION_MESSAGES = 40;

async function seedLongConversation(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "A long conversation" });
  for (let index = 1; index <= CONVERSATION_MESSAGES; index += 1) {
    await createMessage(issue.key, { body: `Conversation message ${index}` }, agent);
  }
  return issue.key;
}

export const listsSeed: BlockSeed<{
  readonly conversation: string;
  readonly other: string;
  readonly refused: string;
}> = {
  name: "foot-sweep long lists",
  params: {},
  run: async () => {
    const refused = await seedRefusedMove();
    const other = await createIssue({ project: "CORE", title: "Ship the parser" });
    await seedFillers();
    return { conversation: await seedLongConversation(), other: other.key, refused: refused.key };
  },
};

export const AGENT_TITLES = Array.from(
  { length: 14 },
  (_, index) => `Agent ${String(index + 1).padStart(2, "0")}`
);

const ENDED_SESSION = "01a04731-0c07-7000-8000-000000000400";

function agentSessions(): FakeSession[] {
  return [
    ...AGENT_TITLES.map((title, index) =>
      listedSession(
        `01a04731-0c07-7000-8000-0000000004${String(index + 1).padStart(2, "0")}`,
        title
      )
    ),
    listedSession(ENDED_SESSION, "Ended"),
  ];
}

export const agentsSeed: BlockSeed<{ readonly refused: string }> = {
  fakes: async () => {
    await setLiveSessions(agentSessions());
    await setSessionLive(ENDED_SESSION, false);
  },
  name: "foot-sweep agents",
  params: {},
  run: async () => {
    const [, move] = await Promise.all([
      (async () => {
        await setLiveSessions(agentSessions());
        await seedUnreadReply(ENDED_SESSION);
        await setSessionLive(ENDED_SESSION, false);
      })(),
      seedRefusedMove(),
    ]);
    return { refused: move.key };
  },
};

export const inboxSeed: BlockSeed<{ readonly approvalAskId: string; readonly refused: string }> = {
  name: "foot-sweep inbox",
  params: {},
  run: async () => {
    const [move, approval] = await Promise.all([seedRefusedMove(), seedApprovalPlace()]);
    return { approvalAskId: approval.approvalAskId, refused: move.key };
  },
};

export const heldFootSeed: BlockSeed<{
  readonly approvalAskId: string;
  readonly moves: readonly string[];
}> = {
  name: "foot-sweep held foot",
  params: {},
  run: async () => {
    const [moves, approval] = await Promise.all([seedRefusedMoves(3), seedApprovalPlace()]);
    return { approvalAskId: approval.approvalAskId, moves: moves.map(({ key }) => key) };
  },
};

export function declineDialogSeed(
  refusedMoves: number
): BlockSeed<{ readonly ask: string; readonly moves: readonly string[] }> {
  return {
    name: "foot-sweep decline dialog",
    params: { refusedMoves },
    run: async () => {
      const moves = await seedRefusedMoves(refusedMoves);
      const issue = await createIssue({ project: "CORE", title: "The replay window" });
      const ask = await createAsk(
        issue.key,
        {
          options: [{ label: "One hour" }, { label: "One day" }],
          question: "Which window does the mirror replay?",
        },
        agent
      );
      return { ask: ask.id, moves: moves.map(({ key }) => key) };
    },
  };
}

export const requestChangesDialogSeed: BlockSeed<{
  readonly issue: string;
  readonly moves: readonly string[];
}> = {
  name: "foot-sweep request changes dialog",
  params: {},
  run: async () => {
    const moves = await seedRefusedMoves(3);
    const issue = await createIssue({
      project: "CORE",
      spec: "The mirror replays one hour.\n",
      title: "The replay window",
    });
    await requestApproval(issue.primary_artifact_id, {}, agent);
    return { issue: issue.key, moves: moves.map(({ key }) => key) };
  },
};

export const versionDialogSeed: BlockSeed<{ readonly issue: string; readonly refused: string }> = {
  name: "foot-sweep version dialog",
  params: {},
  run: async () => {
    const move = await seedRefusedMove();
    const issue = await createIssue({
      project: "CORE",
      spec: "The mirror replays one hour.\n",
      title: "The replay window",
    });
    return { issue: issue.key, refused: move.key };
  },
};

const SUBSCRIBER = "01a04731-0c07-7000-8000-000000000600";

export const unsubscribeDialogSeed: BlockSeed<{ readonly ask: string; readonly issue: string }> = {
  fakes: async ({ issue }) => {
    await setLiveSessions([listedSession(SUBSCRIBER, "Release notes and changelog watcher")]);
    await setInterests([
      { session_id: SUBSCRIBER, topics: [`notifications.dispatch.issue.${issue}.>`] },
    ]);
  },
  name: "foot-sweep unsubscribe dialog",
  params: {},
  run: async () => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "The replay window" });
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "One hour" }, { label: "One day" }], question: "Which window?" },
      agent
    );
    return { ask: ask.id, issue: issue.key };
  },
};

export const LIVE_SESSION = "01a04731-0c07-7000-8000-000000000500";

function liveSession(): FakeSession {
  return {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/foot-sweep",
    last_seen: Date.now() - 5_000,
    machine_id: "foot-sweep-host",
    roles: [],
    session_id: LIVE_SESSION,
    title: "Sweep",
  };
}

export const liveSeed: BlockSeed<{ readonly refused: string }> = {
  fakes: async () => {
    await setLiveSessions([liveSession()]);
    await seedAgentStreamConversations([LIVE_SESSION]);
  },
  name: "foot-sweep live view",
  params: {},
  run: async () => ({ refused: (await seedRefusedMove()).key }),
};

export const CODE_LINES = [
  "const sideways = 'a line of code far wider than the column that holds the document, so the block scrolls sideways';",
  "const under = 'the update banner lies over this block while the step reads its height';",
];

export const AFTER_CODE = "The paragraph after the code block stays where it stands.";

const CODE_SPEC = [
  ...Array.from(
    { length: 24 },
    (_, index) => `Lead paragraph ${index + 1} holds a sentence of the spec before the code.`
  ),
  ["```ts", ...CODE_LINES, "```"].join("\n"),
  AFTER_CODE,
  ...Array.from(
    { length: 24 },
    (_, index) => `Trailing paragraph ${index + 1} holds a sentence of the spec after the code.`
  ),
].join("\n\n");

export const stickySeed: BlockSeed<{
  readonly coded: string;
  readonly plain: string;
  readonly refused: string;
}> = {
  name: "foot-sweep sticky and sideways",
  params: {},
  run: async () => {
    const move = await seedRefusedMove();
    const shipped = await createIssue({ project: "CORE", title: "Ship the parser" });
    const code = await createIssue({ project: "CORE", spec: CODE_SPEC, title: "Sideways code" });
    return { coded: code.key, plain: shipped.key, refused: move.key };
  },
};
