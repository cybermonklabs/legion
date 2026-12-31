import { readFileSync } from "node:fs";

import { type FakeSession, setLiveSessions } from "./agents";
import { answerAsk, createIssue, createProject } from "./api";
import type { Drawn, Lines } from "./ask-header-geometry";
import { indexedBlockAsk } from "./editor";
import { asSession } from "./inbox-threads";
import { resetDatabase } from "./reset";
import { sessionIds } from "./session-ids";

export const planner: FakeSession = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: [],
  session_id: sessionIds.planner,
  title: "Release planner for the ledger mirror",
};

export const asker = asSession(planner);

export async function resetToPlanner(): Promise<void> {
  await resetDatabase();
  await setLiveSessions([planner]);
}

const STYLESHEET = readFileSync(new URL("../web/src/styles.css", import.meta.url), "utf8");

export const DEFAULT_FONT = 16;

export function containerWidth(name: string, rem = DEFAULT_FONT): number {
  const found = new RegExp(`--container-${name}:\\s*([\\d.]+)rem;`).exec(STYLESHEET);
  if (found?.[1] === undefined) {
    throw new Error(`web/src/styles.css's @theme names no --container-${name} in rem`);
  }
  return Number(found[1]) * rem;
}

const ASK_BLOCK_LINE = containerWidth("ask-block-line");
export const ASK_BODY_WIDE = 32 * DEFAULT_FONT;

const CARD_LINES: Lines = [
  [ASK_BODY_WIDE, 1, 3],
  [0, 2, 3],
];

const ANSWERED_BLOCK_LINES: Lines = [
  [ASK_BLOCK_LINE, 1, 2],
  [0, 3, 4],
];

export const CARD_HEADER: Drawn = {
  fields: {
    asked: "[data-ask-card-asked]",
    asker: "[data-ask-card-asked] [data-ask-asker-name]",
    "asker group": "[data-ask-card-asked] > span:last-child > :first-child",
    copy: "[data-copy-ref] button",
    label: "[data-ask-state-label]",
    "live link": '[data-ask-card-asked] a[aria-label^="Open live conversation"]',
    time: "[data-ask-card-asked] time",
  },
  lines: CARD_LINES,
  row: "[data-ask-card-end]",
  sized: "[data-ask-body]",
};

export const ANSWERED_BLOCK: Drawn = {
  fields: {
    answered: "[data-dispatch-ask-answered]",
    asked: "[data-dispatch-ask-asked]",
    asker: "[data-dispatch-ask-asked] > [title]",
    copy: "[data-copy-ref] button",
    decision: "strong",
    label: "[data-ask-state-label]",
    time: "[data-dispatch-ask-asked] time",
    urgency: "[data-dispatch-ask-pill]",
  },
  lines: ANSWERED_BLOCK_LINES,
  row: "header",
};

export const FRAME_HEAD: Drawn = {
  fields: {
    issue: "[data-ask-issue-key]",
    kind: "[data-ask-glyph]",
    more: "[data-ask-more]",
    priority: "[data-ask-head-priority]",
    urgency: "[data-ask-head-urgency]",
  },
  row: "[data-ask-head-controls]",
  sized: ":has(> [data-ask-card-head])",
};

export const READING_VIEW_HEAD: Drawn = {
  ...FRAME_HEAD,
  fields: Object.fromEntries(
    Object.entries(FRAME_HEAD.fields).filter(([name]) => name !== "issue")
  ),
};

export const READING_STRIP: Drawn = {
  fields: { issue: "[data-inbox-reading-title] a" },
  row: "[data-inbox-reading-title]",
};

export const BYLINE: Drawn = {
  fields: {
    asked: "[data-byline-asked]",
    asker: "[data-byline-name]",
    time: "[data-byline-time] time",
  },
  row: "[data-byline-line]",
  sized: "[data-ask-body]",
};

export async function seedAnsweredBlock() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    {
      project: "CORE",
      spec: 'Intro.\n\n:::ask{#decide urgency="blocking" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n',
      title: "Closed block header",
    },
    asker
  );
  const blockAsk = await indexedBlockAsk(issue.key, "decide");
  const answered = await answerAsk(blockAsk.id, {
    expected_edited_at: null,
    selected: ["Left"],
    text: "Left.",
  });
  if (answered.answer === null) throw new Error("the answered ask holds no answer");
  return { answeredAt: answered.answer.at, blockAsk, issue };
}
