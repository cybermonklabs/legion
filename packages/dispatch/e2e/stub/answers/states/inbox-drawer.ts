/** States of `e2e/inbox-drawer.stub.e2e.ts`: one issue `CORE-1` of the project `CORE`, with its
 *  empty spec and one open question of the drawer's session offering Yes and No, which the drawer
 *  lists over the issue's page (`inbox-drawer`) and over the Agents page (`inbox-drawer-shortcut`).
 *
 *  Each is the file's seed, `inbox-drawer.ts#seedAsk`, through the same API writes: the two
 *  states differ only in the question, as the file's two seeds do. */
import { defineState } from "../types";

export interface InboxDrawerScene {
  readonly askId: string;
  readonly issueKey: string;
}

export interface InboxDrawerShortcutScene extends InboxDrawerScene {
  /** How many rows the Inbox page lists: the one question. */
  readonly rows: number;
}

/** The session that asks, as `inbox-drawer.ts#session` acts for it. */
const session = {
  actor: { id: "e2e-inbox-drawer", kind: "session" as const },
  as: "agent" as const,
};

export const INBOX_DRAWER_QUESTION = "Which label for the drawer?";
export const INBOX_DRAWER_SHORTCUT_QUESTION = "Is the shortcut listed?";

/** One question in the drawer over the issue it was asked on. */
export const inboxDrawerState = defineState({
  id: "inbox-drawer",
  fixed: {
    issueKey: "CORE-1",
    specId: "cf769eea-17f7-4a67-b5a8-84c9a0acc75f",
    askId: "239c9eef-65b9-4b18-961a-5bf5f97c3755",
  },
  scene: (ids): InboxDrawerScene => ({ askId: ids.askId, issueKey: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Drawer issue" });
    const ask = await api.createAsk(
      issue.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: INBOX_DRAWER_QUESTION },
      session
    );
    const detail = await api.getIssue(issue.key);
    return { issueKey: issue.key, specId: detail.primary_artifact_id, askId: ask.id };
  },
});

/** The same, for the row that reads the shortcut rather than the panel. */
export const inboxDrawerShortcutState = defineState({
  id: "inbox-drawer-shortcut",
  fixed: {
    issueKey: "CORE-1",
    askId: "9d3297f1-e55f-4c0b-b97c-8727a3c9cb78",
  },
  scene: (ids): InboxDrawerShortcutScene => ({
    askId: ids.askId,
    issueKey: ids.issueKey,
    rows: 1,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Drawer issue" });
    const ask = await api.createAsk(
      issue.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: INBOX_DRAWER_SHORTCUT_QUESTION },
      session
    );
    return { issueKey: issue.key, askId: ask.id };
  },
});
