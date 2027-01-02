import { listedSession, setInterests, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, requestApproval } from "./api";
import { seedRefusedMove, seedRefusedMoves } from "./foot-floats";
import { inboxAt } from "./inbox-pane-scroll";
import type { BlockSeed } from "./reset";

const agent = {
  actor: { id: "e2e-foot-dialogs", kind: "session" as const },
  as: "agent" as const,
};

export type DialogSeed = BlockSeed<{ readonly moves: readonly string[]; readonly path: string }>;

export const declineDialogSeed: DialogSeed = {
  name: "foot-dialogs decline",
  params: {},
  run: async () => {
    const moves = await seedRefusedMoves(3);
    const issue = await createIssue({ project: "CORE", title: "The replay window" });
    const ask = await createAsk(
      issue.key,
      {
        options: [{ label: "One hour" }, { label: "One day" }],
        question: "Which window does the mirror replay?",
      },
      agent
    );
    return { moves: moves.map(({ key }) => key), path: inboxAt(ask.id) };
  },
};

export const requestChangesDialogSeed: DialogSeed = {
  name: "foot-dialogs request changes",
  params: {},
  run: async () => {
    const moves = await seedRefusedMoves(3);
    const issue = await createIssue({
      project: "CORE",
      spec: "The mirror replays one hour.\n",
      title: "The replay window",
    });
    await requestApproval(issue.primary_artifact_id, {}, agent);
    return { moves: moves.map(({ key }) => key), path: `/issues/${issue.key}` };
  },
};

export const versionDialogSeed: BlockSeed<{ readonly issue: string; readonly refused: string }> = {
  name: "foot-dialogs version",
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

export const createIssueDialogSeed: DialogSeed = {
  name: "foot-dialogs create issue",
  params: {},
  run: async () => {
    const move = await seedRefusedMove();
    return { moves: [move.key], path: "/" };
  },
};

const WATCHER = "01a04731-0c07-7000-8000-000000000601";
export const RECIPIENT = "Mirror and replay window watcher";

export const newMessageDialogSeed: DialogSeed = {
  fakes: () => setLiveSessions([listedSession(WATCHER, RECIPIENT)]),
  name: "foot-dialogs new message",
  params: {},
  run: async () => {
    const move = await seedRefusedMove();
    return { moves: [move.key], path: "/" };
  },
};

export const SEARCH_WORDS = "replay window";
const SEARCH_HITS = 16;

export const searchDialogSeed: DialogSeed = {
  name: "foot-dialogs search",
  params: {},
  run: async () => {
    const moves = await seedRefusedMoves(3);
    for (let index = 1; index <= SEARCH_HITS; index += 1) {
      await createIssue({ project: "CORE", title: `The ${SEARCH_WORDS} of mirror ${index}` });
    }
    return { moves: moves.map(({ key }) => key), path: "/projects/CORE/issues" };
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
  name: "foot-dialogs unsubscribe",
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
