import type { Actor } from "../../../web/src/api/types";
import type { Endpoint } from "../endpoint";
import {
  type ConversationRow,
  type ConversationSeed,
  conversationEndpoints,
} from "../endpoints/conversation";
import { referenceReads } from "../endpoints/reference-reads";
import { answeredAt } from "../endpoints/threads";
import type { AskThread, Issue, World } from "../world";
import type { Scenario } from "./scenario";
import { shellScenario } from "./shell";

export const CONVERSATION_KEY = "CORE-40";
export const CONVERSATION_TITLE = "Readable sync log";
export const CONVERSATION_SPEC = "019a2c02-0000-7000-8000-0000000000aa";
const THREAD_CONVERSATION_KEY = "CORE-12";

const ID = (n: number) => `019a2c02-0000-7000-8000-${String(n).padStart(12, "0")}`;

export const CONVERSATION_IDS = {
  answered: ID(4),
  agentReply: ID(2),
  open: ID(8),
  personPost: ID(1),
  personReply: ID(3),
  proposed: ID(5),
  proposedCheck: ID(7),
  settled: ID(9),
  settledCheck: ID(10),
} as const;

function minutesAgo(now: number, minutes: number): string {
  return new Date(now - minutes * 60_000).toISOString();
}

export function conversationSeed(person: string, agent: string, now: number): ConversationSeed {
  const alice: Actor = { id: person, kind: "user" };
  const bot: Actor = { id: agent, kind: "session" };
  const key = CONVERSATION_KEY;
  const ids = CONVERSATION_IDS;
  const post = (id: string) => `dispatch://${key}/comment/${id}`;
  const answeredAt = minutesAgo(now, 50);
  return {
    issue: { key, title: CONVERSATION_TITLE },
    rows: [
      {
        at: minutesAgo(now, 120),
        author: alice,
        id: ids.personPost,
        kind: "comment",
        text: "The sync log is hard to read on a phone. Each line should say what moved and where.",
        under: `dispatch://${key}`,
      },
      {
        at: minutesAgo(now, 110),
        author: bot,
        id: ids.agentReply,
        kind: "comment",
        text: "I can group the log by run, and put the count of moved files first on each line.",
        under: post(ids.personPost),
      },
      {
        at: minutesAgo(now, 100),
        author: alice,
        id: ids.personReply,
        kind: "comment",
        text: "Group it by run, yes. Keep the newest run on top.",
        under: post(ids.agentReply),
      },
      {
        answer: {
          at: answeredAt,
          by: person,
          selected: ["Yes"],
          text: "Yes, until somebody opens it.",
        },
        at: minutesAgo(now, 90),
        author: bot,
        id: ids.answered,
        kind: "ask",
        options: ["Yes", "No"],
        text: "Should a failed run stay at the top of the log until somebody reads it?",
        under: `dispatch://${key}`,
      },
      {
        at: minutesAgo(now, 40),
        author: bot,
        id: ids.proposed,
        kind: "requirement",
        state: "proposed",
        text: "A failed run stays at the top of the log until a person opens it.",
        under: `dispatch://${key}/ask/${ids.answered}`,
      },
      {
        at: minutesAgo(now, 39),
        author: bot,
        fields: {
          negative_control:
            "Sort the runs by time alone: the failed run is not first, and the check fails.",
          when: "before_merge",
        },
        id: ids.proposedCheck,
        kind: "check",
        serves: [`dispatch://requirement/${ids.proposed}`],
        state: "proposed",
        text: "Open the log with one failed run and two finished runs: the failed run is the first line.",
        under: `dispatch://requirement/${ids.proposed}`,
      },
      {
        at: minutesAgo(now, 38),
        author: bot,
        id: ids.settled,
        kind: "requirement",
        state: "settled",
        text: "Each line of the log names what moved and where it went.",
        under: `dispatch://${key}/ask/${ids.answered}`,
      },
      {
        at: minutesAgo(now, 37),
        author: bot,
        fields: {
          negative_control:
            "Leave the target out of one line: the check names that line and fails.",
          when: "before_merge",
        },
        id: ids.settledCheck,
        kind: "check",
        serves: [`dispatch://requirement/${ids.settled}`],
        state: "settled",
        text: "Every line of a sample log holds a source and a target.",
        under: `dispatch://requirement/${ids.settled}`,
      },
      {
        at: minutesAgo(now, 20),
        author: bot,
        id: ids.open,
        kind: "ask",
        options: ["A day", "A week", "A month"],
        text: "How long should the log keep a finished run?",
        under: `dispatch://${key}`,
      },
    ],
  };
}

export const CONVERSATION_ISSUE: Issue = {
  conversationNodes: true,
  key: CONVERSATION_KEY,
  project: "CORE",
  spec: {
    id: CONVERSATION_SPEC,
    text: "# Readable sync log\n\nEach line of the sync log names what moved and where it went.\n",
  },
  title: CONVERSATION_TITLE,
};

function withConversationIssue(world: World): World {
  return {
    ...world,
    conversations: new Map(world.conversations),
    issues: [...world.issues, CONVERSATION_ISSUE],
  };
}

export function threadSeed(thread: AskThread): ConversationSeed {
  const { key, title } = thread.issue;
  const question: ConversationRow = {
    at: thread.at,
    author: thread.author,
    id: thread.id,
    kind: "ask",
    options: [...thread.options],
    readThrough: thread.readThrough,
    text: thread.question,
    under: `dispatch://${key}`,
    ...(thread.answer === null
      ? {}
      : {
          answer: {
            at: answeredAt(thread),
            by: thread.answer.by,
            selected: [...thread.answer.selected],
            text: null,
          },
        }),
  };
  return {
    issue: { key, title },
    rows: [
      question,
      ...thread.replies.map(
        (reply): ConversationRow => ({
          at: reply.at,
          author: reply.author,
          id: reply.id,
          kind: "comment",
          text: reply.body,
          under: `dispatch://${key}/ask/${thread.id}`,
        })
      ),
    ],
  };
}

export function conversationIssue(world: World, rest: readonly Endpoint[]): readonly Endpoint[] {
  const agent = world.agentSessions[0];
  if (agent === undefined) throw new Error("the world holds no agent session");
  const seed = conversationSeed(world.signedInAs.login, agent.session_id, Date.parse(world.at));
  const lease = world.threads.find((thread) => thread.issue.key === THREAD_CONVERSATION_KEY);
  const seeds = lease === undefined ? [seed] : [seed, threadSeed(lease)];
  const endpoints: readonly Endpoint[] = conversationEndpoints(world, seeds, [
    ...rest,
    referenceReads(() => endpoints),
  ]);
  return endpoints;
}

export function conversationScenario(): Scenario {
  const shell = shellScenario();
  const world = withConversationIssue(shell.world);
  return {
    description: "the shell and one issue whose Conversation holds posts, questions and proposals",
    endpoints: conversationIssue(world, shell.endpoints),
    start: `/issues/${CONVERSATION_KEY}/conversation`,
    world,
  };
}
