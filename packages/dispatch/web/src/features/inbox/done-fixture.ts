/**
 * Rows of the answers read (`GET /api/v1/me/answers`) and Done's answered asks, as the tests of
 * Done build them (`done.test.ts`, `DoneControls.test.tsx`, `Inbox.done.test.tsx`).
 */
import type {
  AskAnswer,
  MyAnswerRow,
  MyAnswersResponse,
  MyAnswerToken,
  MyReplyThreadRow,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { replyRow } from "../threads/replies-fixture";
import type { AnsweredAsk } from "./list-row";

/** The reader's answer to the fixture question, chosen in the browser. */
export const SHIP_ANSWER: AskAnswer = {
  at: "2026-10-08T03:00:00Z",
  selected: ["Ship"],
  text: "Go now.",
  user: "alice",
};

/** One answer of the reader's, as the answers read lists it: the current answer to an answered
 *  question on CORE-1, made in the browser, with its event id. */
export function answerEntry(overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return {
    answer: SHIP_ANSWER,
    ask_id: "ask-1",
    ask_kind: "question",
    ask_state: "answered",
    at: SHIP_ANSWER.at,
    current: true,
    edited_at: null,
    event_id: 101,
    kind: "answer",
    owner: { issue: { key: "CORE-1", title: "Release train" } },
    question: "Which release path?",
    ref: "/issues/CORE-1/asks/ask-1",
    ...overrides,
  };
}

/** One reply of the reader's on an ask, as the answers read lists it: never current, and with no
 *  answer or event id. */
export function replyEntry(overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return {
    ask_id: "ask-1",
    ask_kind: "question",
    ask_state: "answered",
    at: "2026-10-08T05:00:00Z",
    current: false,
    edited_at: null,
    kind: "reply",
    owner: { issue: { key: "CORE-1", title: "Release train" } },
    question: "Which release path?",
    ref: "/issues/CORE-1/asks/ask-1",
    reply: { body: "Is Hold safer?", id: "comment-9" },
    ...overrides,
  };
}

/** A personal token an answer was made through: an agent session's, holding `scopes`. */
export function throughToken(scopes: string[] | null, session = "session-agent"): MyAnswerToken {
  return { scopes, session, token_name: "ship-bot" };
}

/** An ask's reply thread the reader dismissed, as the Dismissed read lists it: its thread id is
 *  the ask's id. */
export function dismissedAskThread(
  askId: string,
  dismissedAt: string,
  overrides: Partial<MyReplyThreadRow> = {}
): MyReplyThreadRow {
  return replyRow(askId, {
    dismissed_at: dismissedAt,
    kind: "ask",
    ref: `/issues/CORE-1/asks/${askId}`,
    ...overrides,
  });
}

/** An answered ask of Done out of its entries, newest first, and its dismissed thread if any. */
export function answeredAsk(
  entries: readonly [MyAnswerRow, ...MyAnswerRow[]],
  thread?: MyReplyThreadRow
): AnsweredAsk {
  const [newest] = entries;
  const dismissedAt = thread?.dismissed_at;
  return {
    entries,
    handledAt:
      dismissedAt !== undefined && compareTimestamps(dismissedAt, newest.at) > 0
        ? dismissedAt
        : newest.at,
    id: newest.ask_id,
    keptAt: undefined,
    thread,
  };
}

/** One page of the answers read. */
export function answersPage(
  rows: readonly MyAnswerRow[],
  total = rows.length,
  offset = 0
): MyAnswersResponse {
  return { limit: 50, offset, rows: [...rows], total };
}
