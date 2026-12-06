/** States of `e2e/keyboard.stub.e2e.ts`: `keyboard-chord` is nothing seeded, for the rows that
 *  read the chord indicator over the Agents page; `keyboard-asks` is the issue `CORE-1` with the
 *  session's two questions, each offering three options, which the Inbox rows walk;
 *  `keyboard-board` is the six cards of `keyboard.ts#seedBoard` across Todo, In progress and
 *  Retro.
 *
 *  Each writes the words of `e2e/keyboard-texts.ts`, which the real-stack seed writes too, one
 *  write after another, so every key and every list's order is the same on each run. */
import {
  BOARD_CARDS,
  type BoardCard,
  KEYBOARD_DECISION,
  KEYBOARD_NEWEST_QUESTION,
  KEYBOARD_OLDER_QUESTION,
  KEYBOARD_OPTIONS,
  KEYBOARD_PROJECT,
  KEYBOARD_SESSION,
} from "../../../keyboard-texts";
import { defineState } from "../types";

export interface KeyboardChordScene {
  /** The address the Agents page has, where a key standing alone leaves the reader. */
  readonly agents: string;
  /** The address `g i` goes to. */
  readonly inbox: string;
}

/** No session listed and no issue: the Agents page binds the keymap with nothing on it. */
export const keyboardChordState = defineState({
  id: "keyboard-chord",
  fixed: {},
  scene: (): KeyboardChordScene => ({ agents: "/agents", inbox: "/" }),
  make: async () => ({}),
});

export interface KeyboardAsksScene {
  readonly issueKey: string;
  /** How many rows the Inbox lists: the two questions. */
  readonly rows: number;
}

export const keyboardAsksState = defineState({
  id: "keyboard-asks",
  fixed: {
    issueKey: "CORE-1",
    specId: "c9ef2ba8-40e5-456b-abae-cf5274b14091",
    olderAskId: "ef2eece0-161f-4abb-a182-0f9aece7dcf2",
    newestAskId: "e0713b65-4913-4aba-836e-091c86091c6a",
  },
  scene: (ids): KeyboardAsksScene => ({ issueKey: ids.issueKey, rows: 2 }),
  make: async ({ api }) => {
    await api.createProject(KEYBOARD_PROJECT);
    const issue = await api.createIssue({
      project: KEYBOARD_PROJECT.key,
      title: KEYBOARD_DECISION,
    });
    const options = KEYBOARD_OPTIONS.map(({ label }) => ({ label }));
    const older = await api.createAsk(
      issue.key,
      { options, question: KEYBOARD_OLDER_QUESTION },
      KEYBOARD_SESSION
    );
    const newest = await api.createAsk(
      issue.key,
      { options, question: KEYBOARD_NEWEST_QUESTION },
      KEYBOARD_SESSION
    );
    return {
      issueKey: issue.key,
      specId: issue.primary_artifact_id,
      olderAskId: older.id,
      newestAskId: newest.id,
    };
  },
});

export type KeyboardBoardScene = Readonly<
  Record<keyof typeof BOARD_CARDS, { readonly key: string }>
>;

export const keyboardBoardState = defineState({
  id: "keyboard-board",
  fixed: {
    alpha: "CORE-1",
    alphaSpecId: "3941c29f-aa43-4eb4-8b77-cda227c92b4f",
    bravo: "CORE-2",
    bravoSpecId: "d14c7e8d-969f-49cf-aacc-0244d94e6909",
    charlie: "CORE-3",
    charlieSpecId: "43173640-31fe-429b-87db-3203b6ea3141",
    delta: "CORE-4",
    deltaSpecId: "19e8c791-7af3-44f9-99eb-0227d2e49c93",
    echo: "CORE-5",
    echoSpecId: "d90f9c0b-3e66-40d3-a987-77fbf9d7ec0a",
    foxtrot: "CORE-6",
    foxtrotSpecId: "25c62c2d-7a2e-4efe-b580-91e53bc81df7",
  },
  scene: (ids): KeyboardBoardScene => ({
    alpha: { key: ids.alpha },
    bravo: { key: ids.bravo },
    charlie: { key: ids.charlie },
    delta: { key: ids.delta },
    echo: { key: ids.echo },
    foxtrot: { key: ids.foxtrot },
  }),
  make: async ({ api }) => {
    await api.createProject(KEYBOARD_PROJECT);
    const card = async ({ title, status }: BoardCard) => {
      const issue = await api.createIssue({ project: KEYBOARD_PROJECT.key, title });
      await api.patchIssue(issue.key, { status });
      return issue;
    };
    const alpha = await card(BOARD_CARDS.alpha);
    const bravo = await card(BOARD_CARDS.bravo);
    const charlie = await card(BOARD_CARDS.charlie);
    const delta = await card(BOARD_CARDS.delta);
    const echo = await card(BOARD_CARDS.echo);
    const foxtrot = await card(BOARD_CARDS.foxtrot);
    return {
      alpha: alpha.key,
      alphaSpecId: alpha.primary_artifact_id,
      bravo: bravo.key,
      bravoSpecId: bravo.primary_artifact_id,
      charlie: charlie.key,
      charlieSpecId: charlie.primary_artifact_id,
      delta: delta.key,
      deltaSpecId: delta.primary_artifact_id,
      echo: echo.key,
      echoSpecId: echo.primary_artifact_id,
      foxtrot: foxtrot.key,
      foxtrotSpecId: foxtrot.primary_artifact_id,
    };
  },
});
