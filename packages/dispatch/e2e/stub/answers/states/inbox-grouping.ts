/** State of `e2e/inbox-grouping.stub.e2e.ts`: rows across three priority bands and both turn
 *  bands. `CORE-1` holds a P0 issue's ask; `CORE-2`, at P2, holds three, of which the last is
 *  handed back to its session by the reader's question under it; and the project document
 *  "Banded document" holds an ask of its own, which no issue's priority reaches.
 *
 *  It is the file's own seed through the same API writes, in its order. The Inbox orders the
 *  rows by resolved priority, then the person's turn before the session's, then the newest write
 *  first (`api/inbox.go#listInbox`): every ask is made after the one before it, so no two rows tie
 *  on all three and the order is the same on every run. */
import { defineState } from "../types";

export interface InboxGroupingScene {
  /** The ask handed back to its session, which the turn bands put apart. */
  readonly handed: string;
  /** Every row the Inbox lists, in the order they were made. */
  readonly rows: readonly string[];
  /** The document's ask, which has no issue and so no priority. */
  readonly unbanded: string;
}

/** The session that asks, as the file's seed acts for it. */
const session = {
  actor: { id: "e2e-inbox-grouping", kind: "session" as const },
  as: "agent" as const,
};

export const inboxGroupingState = defineState({
  id: "inbox-grouping",
  fixed: {
    urgentIssue: "CORE-1",
    steadyIssue: "CORE-2",
    urgentAsk: "01b9797a-2115-4c45-a4b5-204f9b9e7f37",
    steadyFirst: "bf033fa7-0804-48da-9cfa-57f83928f9b3",
    steadySecond: "34609353-9216-4312-9475-7f4cb1e472f4",
    handed: "01339a05-0c36-4960-ae3c-c1c0a02bba79",
    reply: "7123103b-e9fc-4a7f-8fc1-92225250079a",
    documentId: "21800f03-25e3-45bc-9cdb-c0a0899cf1fe",
    documentAsk: "445379e4-df93-43c6-9299-e6b993263746",
  },
  scene: (ids): InboxGroupingScene => ({
    handed: ids.handed,
    rows: [ids.urgentAsk, ids.steadyFirst, ids.steadySecond, ids.handed, ids.documentAsk],
    unbanded: ids.documentAsk,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const urgent = await api.createIssue({ project: "CORE", title: "Urgent issue" });
    await api.patchIssue(urgent.key, { priority: 0 });
    const steady = await api.createIssue({ project: "CORE", title: "Steady issue" });
    await api.patchIssue(steady.key, { priority: 2 });

    const urgentAsk = await api.createAsk(urgent.key, { question: "Urgent ask" }, session);
    const steadyFirst = await api.createAsk(steady.key, { question: "Steady first" }, session);
    const steadySecond = await api.createAsk(steady.key, { question: "Steady second" }, session);
    const handed = await api.createAsk(steady.key, { question: "Handed back" }, session);
    // The reader asks for clarification instead of answering, which hands this one to its
    // session: the row the **Waiting on** grouping puts in a band of its own.
    const reply = await api.createComment(steady.key, {
      ask_id: handed.id,
      body: "Which widths matter?",
    });

    const document = await api.createProjectDocument("CORE", {
      content: "# Banded document\n",
      name: "Banded document",
    });
    const documentAsk = await api.createArtifactAsk(
      document.artifact.id,
      { question: "Document ask" },
      session
    );
    return {
      urgentIssue: urgent.key,
      steadyIssue: steady.key,
      urgentAsk: urgentAsk.id,
      steadyFirst: steadyFirst.id,
      steadySecond: steadySecond.id,
      handed: handed.id,
      reply: reply.id,
      documentId: document.artifact.id,
      documentAsk: documentAsk.id,
    };
  },
});
