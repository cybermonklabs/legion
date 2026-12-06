/** States of `e2e/keyboard-inbox.stub.e2e.ts`, one per seed of the file:
 *
 *  - `keyboard-inbox`: `keyboard-inbox.ts#seedInbox`, three asks on three issues, which the marks,
 *    the bulk picker, the refusals and the shortcut help are read over;
 *  - `keyboard-inbox-twins`, `-assignee`, `-agent-filter` and `-answering`: the file's own seeds of
 *    two questions on one issue beside a third, the reader's ask beside Bob's, two agents asking on
 *    one issue, and a question to mark beside one with options;
 *  - `keyboard-inbox-pane`: `keyboard-inbox.ts#seedPane`, the reading pane's request to approve a
 *    long document and its question in none;
 *  - `keyboard-inbox-empty`: nothing at all;
 *  - `keyboard-inbox-unknown-asks`: the two asks the bulk snooze rows mark first, by the ids the
 *    browser holds of them, which this state makes nothing for, so the server holds no ask under
 *    either and refuses their snooze 404 (plan section 6).
 *
 *  The 401 of the first marked ask is no state of its own: it is the `keyboard-inbox` state's ask,
 *  snoozed by alice's session after `POST /auth/logout` signed it out (`loggedOutUser`, which the
 *  value test sends last of the state's entries). Every state writes one step after another, so
 *  every key and the Inbox's order are the same on each run. */
import {
  HANDOVER,
  INBOX_PROJECT,
  INBOX_TITLES,
  inboxQuestion,
  PANE_PROJECT,
  type PaneSeed,
  RETRY,
  RETRY_QUESTION,
  session,
} from "../../../keyboard-inbox-texts";
import { defineState } from "../types";

/** What the plain Inbox's rows read of their scene: how many rows it lists. */
export interface KeyboardInboxScene {
  readonly rows: number;
}

/** The asks of the plain Inbox as the browser holds them; the first two the Inbox lists, the
 *  third and the second made, are the ones the bulk snooze rows mark. */
const THIRD_ASK = "36bb930c-745a-4556-89df-34f7420c0f27";
const SECOND_ASK = "80d0b407-c479-4f10-80b4-1d1ca127c2fd";

export const keyboardInboxState = defineState({
  id: "keyboard-inbox",
  fixed: {
    firstKey: "CORE-1",
    firstSpecId: "5110216f-a5a5-4342-9fb5-05c666f9d41c",
    firstAskId: "3829abf9-e596-4eb9-a791-b415df110e3a",
    secondKey: "CORE-2",
    secondAskId: SECOND_ASK,
    thirdKey: "CORE-3",
    thirdAskId: THIRD_ASK,
  },
  scene: (): KeyboardInboxScene => ({ rows: 3 }),
  make: async ({ api }) => {
    await api.createProject(INBOX_PROJECT);
    const made: { key: string; specId: string; askId: string }[] = [];
    for (const title of INBOX_TITLES) {
      const issue = await api.createIssue({ project: INBOX_PROJECT.key, title });
      const ask = await api.createAsk(issue.key, { question: inboxQuestion(title) }, session);
      made.push({ key: issue.key, specId: issue.primary_artifact_id, askId: ask.id });
    }
    const [first, second, third] = made;
    if (first === undefined || second === undefined || third === undefined) {
      throw new Error("the plain Inbox's seed made fewer than three asks");
    }
    return {
      firstKey: first.key,
      firstSpecId: first.specId,
      firstAskId: first.askId,
      secondKey: second.key,
      secondAskId: second.askId,
      thirdKey: third.key,
      thirdAskId: third.askId,
    };
  },
});

/** The two asks the bulk snooze rows mark, under the browser's ids, with nothing made: each id is
 *  one the server holds no ask for, which it refuses `404 NOT_FOUND` "no ask <id>"
 *  (`api/ask_snooze.go#snoozeAskIn`). */
export const keyboardInboxUnknownAsksState = defineState({
  id: "keyboard-inbox-unknown-asks",
  fixed: { listedFirstAskId: THIRD_ASK, listedSecondAskId: SECOND_ASK },
  scene: (): KeyboardInboxScene => ({ rows: 3 }),
  make: async () => ({ listedFirstAskId: THIRD_ASK, listedSecondAskId: SECOND_ASK }),
});

/** Two questions that agree far past any cut, so only their position tells them apart. */
const TWIN_QUESTIONS = {
  a: "Which of the two long-running migration strategies should we adopt: A?",
  b: "Which of the two long-running migration strategies should we adopt: B?",
} as const;

/** Two questions on one issue and a third on its own, for the names the controls carry. */
export const keyboardInboxTwinsState = defineState({
  id: "keyboard-inbox-twins",
  fixed: {
    twinsKey: "CORE-1",
    twinAAskId: "331fa215-8c2a-4da5-814d-bc2ac8f395dd",
    twinBAskId: "f98b78de-df8e-4980-ac35-367d25805445",
    aloneKey: "CORE-2",
    aloneAskId: "b455cb56-4353-4af8-932e-f712372518e3",
  },
  scene: (): KeyboardInboxScene => ({ rows: 3 }),
  make: async ({ api }) => {
    await api.createProject(INBOX_PROJECT);
    const twins = await api.createIssue({
      project: INBOX_PROJECT.key,
      title: "Two asks on one issue",
    });
    const twinA = await api.createAsk(twins.key, { question: TWIN_QUESTIONS.a }, session);
    const twinB = await api.createAsk(twins.key, { question: TWIN_QUESTIONS.b }, session);
    const alone = await api.createIssue({ project: INBOX_PROJECT.key, title: "Release checklist" });
    const aloneAsk = await api.createAsk(alone.key, { question: "Ship it?" }, session);
    return {
      twinsKey: twins.key,
      twinAAskId: twinA.id,
      twinBAskId: twinB.id,
      aloneKey: alone.key,
      aloneAskId: aloneAsk.id,
    };
  },
});

export interface KeyboardInboxAssigneeScene {
  /** Bob's ask, which narrowing to the reader takes off the list. */
  readonly hiddenAskId: string;
}

/** One ask of the reader's own and one of Bob's, so narrowing to the reader takes a row off the
 *  list while its mark is still made. */
export const keyboardInboxAssigneeState = defineState({
  id: "keyboard-inbox-assignee",
  fixed: {
    mineKey: "CORE-1",
    mineAskId: "086eb45e-3cd8-43c2-b4e0-d56a301b5686",
    theirsKey: "CORE-2",
    hiddenAskId: "654fe233-3829-4d1a-9cf2-0790c60de5f7",
  },
  scene: (ids): KeyboardInboxAssigneeScene => ({ hiddenAskId: ids.hiddenAskId }),
  make: async ({ api }) => {
    await api.createProject(INBOX_PROJECT);
    const mine = await api.createIssue({ project: INBOX_PROJECT.key, title: "Mine to answer" });
    await api.patchIssue(mine.key, { assignee: "alice" });
    const mineAsk = await api.createAsk(mine.key, { question: "Ship it?" }, session);
    const theirs = await api.createIssue({ project: INBOX_PROJECT.key, title: "Bob answers this" });
    await api.patchIssue(theirs.key, { assignee: "bob" });
    const hidden = await api.createAsk(theirs.key, { question: "Hold it?" }, session);
    return {
      mineKey: mine.key,
      mineAskId: mineAsk.id,
      theirsKey: theirs.key,
      hiddenAskId: hidden.id,
    };
  },
});

/** The second agent that asks on the issue, whose `?agent=` chip narrows the list to its ask. */
export const OTHER_AGENT = {
  actor: { id: "e2e-other-agent", kind: "session" as const },
  as: "agent" as const,
};

export interface KeyboardInboxAgentFilterScene {
  readonly agent: string;
  readonly fromOtherAskId: string;
  readonly fromSessionAskId: string;
}

/** Two agents asking on one issue, so the `?agent=` chip narrows the list to one of them. */
export const keyboardInboxAgentFilterState = defineState({
  id: "keyboard-inbox-agent-filter",
  fixed: {
    issueKey: "CORE-1",
    fromOtherAskId: "b33d35e5-b058-43ee-9336-eaaf50592a59",
    fromSessionAskId: "efd04572-9736-4fda-a1c4-94c01d262b5b",
  },
  scene: (ids): KeyboardInboxAgentFilterScene => ({
    agent: OTHER_AGENT.actor.id,
    fromOtherAskId: ids.fromOtherAskId,
    fromSessionAskId: ids.fromSessionAskId,
  }),
  make: async ({ api }) => {
    await api.createProject(INBOX_PROJECT);
    const issue = await api.createIssue({
      project: INBOX_PROJECT.key,
      title: "Two agents, one issue",
    });
    await api.patchIssue(issue.key, { assignee: "alice" });
    const fromOther = await api.createAsk(
      issue.key,
      { question: "From another agent?" },
      OTHER_AGENT
    );
    const fromSession = await api.createAsk(issue.key, { question: "Ship it?" }, session);
    return {
      issueKey: issue.key,
      fromOtherAskId: fromOther.id,
      fromSessionAskId: fromSession.id,
    };
  },
});

/** One question to mark and one with options to answer. */
export const keyboardInboxAnsweringState = defineState({
  id: "keyboard-inbox-answering",
  fixed: {
    markedKey: "CORE-1",
    markedAskId: "5388e278-d1d5-482d-969c-d3cfdef5276d",
    answeringKey: "CORE-2",
    answeringAskId: "30fbb598-2010-4228-b1b3-d4195d53861a",
  },
  scene: (): KeyboardInboxScene => ({ rows: 2 }),
  make: async ({ api }) => {
    await api.createProject(INBOX_PROJECT);
    const marked = await api.createIssue({ project: INBOX_PROJECT.key, title: "Marked" });
    const markedAsk = await api.createAsk(marked.key, { question: "Which release?" }, session);
    const answering = await api.createIssue({ project: INBOX_PROJECT.key, title: "Answering" });
    const answeringAsk = await api.createAsk(
      answering.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way?" },
      session
    );
    return {
      markedKey: marked.key,
      markedAskId: markedAsk.id,
      answeringKey: answering.key,
      answeringAskId: answeringAsk.id,
    };
  },
});

/** The reading pane's two questions: a request to approve a document, and a question in none. */
export const keyboardInboxPaneState = defineState({
  id: "keyboard-inbox-pane",
  fixed: {
    approvalKey: "PANE-1",
    specId: "2f82770d-0fea-4326-b052-9b0c7d506e28",
    approvalAskId: "054cce3c-744d-449e-bd65-7dac0e596de4",
    cardKey: "PANE-2",
    cardAskId: "f8a862ad-c126-4469-8235-8ce62c076080",
  },
  scene: (ids): PaneSeed => ({ approvalAskId: ids.approvalAskId, cardAskId: ids.cardAskId }),
  make: async ({ api }) => {
    await api.createProject(PANE_PROJECT);
    const handover = await api.createIssue({
      project: PANE_PROJECT.key,
      spec: HANDOVER.spec,
      title: HANDOVER.title,
    });
    await api.patchIssue(handover.key, { priority: HANDOVER.priority });
    const approval = api.withOpenedAsk(
      await api.requestApproval(
        handover.primary_artifact_id,
        { summary: HANDOVER.summary },
        session
      )
    );
    const retry = await api.createIssue({ project: PANE_PROJECT.key, title: RETRY.title });
    await api.patchIssue(retry.key, { priority: RETRY.priority });
    const card = await api.createAsk(
      retry.key,
      { options: RETRY.options.map(({ label }) => ({ label })), question: RETRY_QUESTION },
      session
    );
    return {
      approvalKey: handover.key,
      specId: handover.primary_artifact_id,
      approvalAskId: approval.ask.id,
      cardKey: retry.key,
      cardAskId: card.id,
    };
  },
});

/** Nothing at all, for the Inbox that lists nothing. */
export const keyboardInboxEmptyState = defineState({
  id: "keyboard-inbox-empty",
  fixed: {},
  scene: (): KeyboardInboxScene => ({ rows: 0 }),
  make: async () => ({}),
});
