import type {
  AskAnswer,
  MyAnswerRow,
  MyAnswersResponse,
  MyAnswerToken,
  MyReplyThreadRow,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { replyRow } from "../threads/replies-fixture";
import type { DoneAnswer } from "./done";
import type { AnsweredAsk } from "./list-row";

export const SHIP_ANSWER: AskAnswer = {
  at: "2026-10-08T03:00:00Z",
  selected: ["Ship"],
  text: "Go now.",
  user: "alice",
};

export function answerEntry(overrides: Partial<DoneAnswer> = {}): DoneAnswer {
  return {
    agreement: null,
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
    through_token: null,
    waiting_on_person: null,
    ...overrides,
  };
}

type DoneReply = Extract<MyAnswerRow, { kind: "reply" }>;

export function replyEntry(overrides: Partial<DoneReply> = {}): DoneReply {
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
    waiting_on_person: null,
    ...overrides,
  };
}

export function throughToken(scopes: string[] | null, session = "session-agent"): MyAnswerToken {
  return { scopes, session, token_name: "ship-bot" };
}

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

export function answersPage(
  rows: readonly MyAnswerRow[],
  total = rows.length,
  offset = 0
): MyAnswersResponse {
  return { items: [...rows], limit: 50, offset, total };
}
