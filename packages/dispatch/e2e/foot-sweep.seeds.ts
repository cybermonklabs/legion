/**
 * `e2e/foot-sweep.e2e.ts`'s seeded states, and the words and ids of them its rows read. The run
 * seeds each once, before the first row, in one stack, and puts a copy of it in each other stack's
 * Postgres (`runSeeds`, e2e/run-block-states.ts); each row then reads a fresh copy of its state
 * (`blockState`, e2e/test.ts). It is a module of its own, apart from the spec, because the run
 * seeds them in processes of their own, which load no spec.
 */

import {
  type FakeSession,
  listedSession,
  seedUnreadReply,
  setLiveSessions,
  setSessionLive,
} from "./agents";
import { createAsk, createIssue, createMessage, seedAgentStreamConversations } from "./api";
import { expectTimeout } from "./expect-timeout";
import { seedFillers, seedRefusedMove } from "./foot-floats";
import { seedApprovalPlace } from "./inbox-pane-scroll";
import type { BlockSeed } from "./reset";
import type { ReviewSeed } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { reviewSessions } from "./workspace";

/** The open issue of the review corpus whose change the rows by route group refuse
 *  (`e2e/workspace.ts` writes it): it stands under no epic, so taking it out of one changes
 *  nothing a reviewed page draws. */
const REFUSED_TITLE = "Snooze an Inbox row until tomorrow";

/** The review corpus every row by route group reads, and the key of its issue those rows refuse a
 *  change of. The seed's waits give up at the bound the rows' own assertions use. The corpus's
 *  registry of live sessions is the fake Envoy's, which each row's reset of the fakes clears, so it
 *  is written again for each row. */
export const reviewCorpus: BlockSeed<{ readonly review: ReviewSeed; readonly refused: string }> = {
  fakes: () => setLiveSessions(reviewSessions),
  name: "foot-sweep review corpus",
  params: {},
  run: async (api) => {
    const review = await seedReviewRoutes({ boundMs: expectTimeout });
    const refused = (await api.listIssues("CORE")).find((issue) => issue.title === REFUSED_TITLE);
    if (refused === undefined) throw new Error(`The review corpus holds no "${REFUSED_TITLE}"`);
    return { refused: refused.key, review };
  },
};

/** The session that asks the margin's questions and writes the Conversation's messages. */
const agent = {
  actor: { id: "e2e-foot-sweep", kind: "session" as const },
  as: "agent" as const,
};

/** Twelve words of the spec, each the anchor of one question in the margin. */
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

/** An issue whose spec holds a paragraph for each of `MARGIN_WORDS` and a question anchored to
 *  each word, so its margin holds a card for each, as the foot row of `e2e/issues-table.e2e.ts`
 *  seeds the margin's column. Answers its key. */
async function seedMarginIssue(): Promise<string> {
  const issue = await createIssue({
    project: "CORE",
    spec: `${MARGIN_WORDS.map(
      (word) => `The ${word} part holds one line of the review, long enough to wrap on a phone.`
    ).join("\n\n")}\n`,
    title: "Margin review",
  });
  // One at a time, so the margin lists the cards in the order the words stand.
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

/** The issue page's two rows' state: the refused move and the issue of `seedMarginIssue`. */
export const marginSeed: BlockSeed<{ readonly refused: string; readonly reviewed: string }> = {
  name: "foot-sweep margin issue",
  params: {},
  run: async () => {
    const refused = await seedRefusedMove();
    return { refused: refused.key, reviewed: await seedMarginIssue() };
  },
};

/** How many messages the Conversation row seeds: forty run the tab thousands of pixels past a
 *  desktop window (`e2e/conversation.e2e.ts` measured 2,700 px at 1280x720). */
export const CONVERSATION_MESSAGES = 40;

/** An issue whose Conversation holds `CONVERSATION_MESSAGES` messages, the newest last written.
 *  Answers its key. */
async function seedLongConversation(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "A long conversation" });
  // One at a time: the server appends one event at a time per issue, so a burst costs the same,
  // and the tab lists the messages in the order they were written.
  for (let index = 1; index <= CONVERSATION_MESSAGES; index += 1) {
    await createMessage(issue.key, { body: `Conversation message ${index}` }, agent);
  }
  return issue.key;
}

/** The state of the rows that read a long list: the issues table's, the Board's, the
 *  Conversation's and the moment's. The refused move, one issue more, the fillers that run the
 *  table's box and the Board's Triage column past the window, and an issue whose Conversation the
 *  forty messages run past it (`seedLongConversation`). Each row reads only its part; the four
 *  seeds this one replaced made the same forty-odd issues three times over, which was most of the
 *  file's seed time (INFRA-8839 B0's timing of each seed). */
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

/** The titles of the Agents page's fourteen live sessions. */
export const AGENT_TITLES = Array.from(
  { length: 14 },
  (_, index) => `Agent ${String(index + 1).padStart(2, "0")}`
);

/** The Agents page's session that ended with an unread reply. */
const ENDED_SESSION = "01a04731-0c07-7000-8000-000000000400";

/** The Agents page's sessions: one for each of `AGENT_TITLES`, and the ended one. Each is seen 5 s
 *  before the call (`listedSession`). */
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

/** The Agents page's row's state: the refused move, and the ended session's unread reply. The
 *  registry is the fake Envoy's, which each row's reset of the fakes clears: `fakes` writes it
 *  again, with the ended session no longer live. */
export const agentsSeed: BlockSeed<{ readonly refused: string }> = {
  fakes: async () => {
    await setLiveSessions(agentSessions());
    await setSessionLive(ENDED_SESSION, false);
  },
  name: "foot-sweep agents",
  params: {},
  // The Agents setup and the issues setup touch nothing in common, so each chain goes out
  // beside the other, and each keeps its own order.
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

/** The Inbox row's state: the refused move, and an approval whose document runs far past the
 *  reading pane (`seedApprovalPlace`). */
export const inboxSeed: BlockSeed<{ readonly approvalAskId: string; readonly refused: string }> = {
  name: "foot-sweep inbox",
  params: {},
  run: async () => {
    const [move, approval] = await Promise.all([seedRefusedMove(), seedApprovalPlace()]);
    return { approvalAskId: approval.approvalAskId, refused: move.key };
  },
};

/** The live session the live view rows read. Its id is a UUID, which Dispatch's agent routes
 *  require. */
export const LIVE_SESSION = "01a04731-0c07-7000-8000-000000000500";

/** The live session, whose conversation is at the stream's limit, seen five seconds ago. */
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

/** The live view's two rows' state, as the live view row of `e2e/issues-table.e2e.ts` seeds it:
 *  the refused move, and the live session's transcript at the stream's limit. Only the move is in
 *  the database the copy carries. The session is the fake Envoy's, which each row's reset of the
 *  fakes clears, and its transcript is the replay the server's agent stream answers a viewer
 *  with, which no copy of the database carries either: both are published again for each row,
 *  after its copy (`fakes`). */
export const liveSeed: BlockSeed<{ readonly refused: string }> = {
  fakes: async () => {
    await setLiveSessions([liveSession()]);
    await seedAgentStreamConversations([LIVE_SESSION]);
  },
  name: "foot-sweep live view",
  params: {},
  run: async () => ({ refused: (await seedRefusedMove()).key }),
};

/** The lines of a code block wider than any document column here, which the sideways step puts
 *  under the update banner. */
export const CODE_LINES = [
  "const sideways = 'a line of code far wider than the column that holds the document, so the block scrolls sideways';",
  "const under = 'the update banner lies over this block while the step reads its height';",
];

/** The paragraph right after the code block, which must not move. */
export const AFTER_CODE = "The paragraph after the code block stays where it stands.";

/** A spec with the code block in its middle: enough paragraphs above it that the window can
 *  scroll it down to the banner, and below it that the window can scroll that far. */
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

/** The sticky and sideways row's state: the refused move, the issue whose Review margin Pending
 *  changes lies over, and the issue of `CODE_SPEC`. */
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

/** The run's seeds of this spec (e2e/run-block-states.ts): every state a row reads, the costliest
 *  first, so the stacks that seed them side by side each take one of those. */
export const runSeeds: readonly BlockSeed[] = [
  listsSeed,
  reviewCorpus,
  marginSeed,
  agentsSeed,
  inboxSeed,
  liveSeed,
  stickySeed,
];
