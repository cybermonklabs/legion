import type {
  AskAnswer,
  MyAnswerRow,
  MyAnswersResponse,
  MyAnswerToken,
  MyRepliesResponse,
  MyReplyThreadRow,
} from "@legion/contracts";
import type { MyThreadsV2, PageOfMyAnswerRow } from "@legion/contracts/dispatch-api-v2";
import type { api } from "../../api/client";
import { rowLabelsOf } from "../../api/inbox-one-read";
import { compareTimestamps } from "../../lib/timestamps";
import { replyRow } from "../threads/replies-fixture";
import type { AnsweredAsk } from "./list-row";

export const SHIP_ANSWER: AskAnswer = {
  at: "2026-10-08T03:00:00Z",
  selected: ["Ship"],
  text: "Go now.",
  user: "alice",
};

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
  return { limit: 50, offset, rows: [...rows], total };
}

const carriedLabels = (row: object): string[] => [...(rowLabelsOf(row) ?? [])];

export function threadsV2Of(page: MyRepliesResponse): MyThreadsV2 {
  return {
    as_of: page.as_of ?? "2026-10-12T00:00:00Z",
    items: (page.rows ?? []).map((row) => ({ ...row, labels: carriedLabels(row) })) as NonNullable<
      MyThreadsV2["items"]
    >,
    limit: page.limit,
    offset: page.offset,
    total: page.total ?? null,
  };
}

export function answersV2Of(page: MyAnswersResponse): PageOfMyAnswerRow {
  return {
    items: (page.rows ?? []).map(({ event_id, through_token, waiting_on_person, ...row }) => ({
      ...row,
      ...(row.kind === "answer"
        ? { agreement: null, event_id, through_token: through_token ?? null }
        : {}),
      labels: carriedLabels(row),
      waiting_on_person: waiting_on_person ?? null,
    })) as NonNullable<PageOfMyAnswerRow["items"]>,
    limit: page.limit,
    offset: page.offset,
    total: page.total,
  };
}

type AnswersV2Page = Parameters<typeof api.listMyAnswersV2>[0];

export function answeringV2(
  read: (page: AnswersV2Page) => MyAnswersResponse | Promise<MyAnswersResponse>
): (page: AnswersV2Page) => Promise<PageOfMyAnswerRow> {
  return async (page) => answersV2Of(await read(page));
}

type ThreadsV2Page = Parameters<typeof api.listMyThreadsV2>[0];

export function threadingV2(
  read: (page: ThreadsV2Page) => MyRepliesResponse | Promise<MyRepliesResponse>
): (page: ThreadsV2Page) => Promise<MyThreadsV2> {
  return async (page) => threadsV2Of(await read(page));
}
