import type { Page } from "@playwright/test";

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

export const DEFAULT_FONT = 16;

export const ASK_BODY_WIDE = 32 * DEFAULT_FONT;

const CARD_LINES: Lines = [
  [ASK_BODY_WIDE, 1, 3],
  [0, 2, 3],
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

export async function answeredBlockLayout(page: Page): Promise<Drawn> {
  const breakpoint = await page.evaluate(() => {
    const root = getComputedStyle(document.documentElement);
    const token = root.getPropertyValue("--container-ask-block-line").trim();
    const rem = Number(token.slice(0, -3));
    if (!token.endsWith("rem") || !Number.isFinite(rem) || rem <= 0) {
      throw new Error(`the page's ask-header breakpoint is not a positive rem length: ${token}`);
    }
    return rem * Number.parseFloat(root.fontSize);
  });
  return {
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
    lines: [
      [breakpoint, 1, 2],
      [0, 3, 4],
    ],
    row: "header",
  };
}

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
