import type { HeartbeatMail, SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import {
  type Follows,
  newFollows as followsOf,
  isHostAsked,
  type ListCall,
  type SessionMailOptions,
  startList,
} from "../../src/native/follows";
import { wholeList as hostNamed, takeAnswer as takeWhile } from "../../src/native/list-answer";
import { endAsk, pastGaps, saveNews } from "../../src/native/list-save";
import type { TopicChange } from "../../src/native/session-news";
import { hexId } from "./hex-id";

export const follow = (id: string, topic = id): TopicChange => ({ id, topic, kind: "follow" });
export const unfollow = (id: string, topic = id): TopicChange => ({ id, topic, kind: "unfollow" });
export const SESSION = "me";
export const newFollows = (options: Omit<SessionMailOptions, "listConfirmedAt">): Follows =>
  followsOf(SESSION, { listConfirmedAt: 0, ...options });
export type ListAnswer = SessionListResult | "list_too_large";
export const writeOf = (seq: number | bigint, log_id = "l1"): string => hexId(log_id, seq);
export const list = (seq = 10, topics: readonly string[] = [], log_id = "l1"): SessionList => ({
  log_id,
  list_seq: BigInt(seq),
  write: writeOf(seq, log_id),
  list_id: `list-${seq}`,
  topics,
  leaves_out: [],
  taken_off: new Map(),
});
export const changed = (value: SessionList): ListAnswer => ({
  status: "changed",
  list: value,
  context_id: "c".repeat(64),
});
export const stored = (value = list()): ListAnswer => ({
  status: "stored",
  list: value,
  refused: [],
  added: [],
});
export function send(state: Follows, now = 0): { state: Follows; call: ListCall } {
  const sent = startList(state, now);
  if (sent === undefined) throw new Error("no list is due");
  return sent;
}
export const takeAnswer = (
  state: Follows,
  call: ListCall,
  word: ListAnswer,
  now: number,
  random: () => number,
  saving?: number
): Follows => takeWhile(state, call, word, now, random, saving);
export const nextList = (state: Follows, now: number): ListCall | undefined =>
  startList(state, now)?.call;
export function answer(state: Follows, word: ListAnswer, now = 0): Follows {
  const sent = send(state, now);
  return takeAnswer(sent.state, sent.call, word, now, () => 0);
}
export function saved(state: Follows): Follows {
  const pending = state.news[0];
  if (pending === undefined) return state;
  return saved(saveNews(state, pending.id));
}
export function asked(state: Follows): Follows {
  const [first] = state.news;
  return first === undefined || state.hostQuestion === undefined || isHostAsked(state)
    ? state
    : asked(saveNews(state, first.id));
}
export const wholeListAfterMark = (
  state: Follows,
  words: Parameters<typeof hostNamed>[1]
): Follows => hostNamed(asked(state), words);
export const besidesId = ({ newestList, ...state }: Follows): Omit<Follows, "newestList"> => state;
export function forgotten(state: Follows): Follows {
  return saved(answer(state, { status: "no_list", last_write: null }));
}
export function asStored(seq: number, topics: readonly string[]) {
  return { status: "stored" as const, list: list(seq, topics), refused: [], added: [] };
}
export type SavedList = NonNullable<SessionMailOptions["savedList"]>;
export const hostList = (topics: readonly string[] = ["T"], listSeq = 10n): SavedList => ({
  at: { logId: "l1", listSeq, write: writeOf(listSeq) },
  topics,
});
/** A program that starts from what the host has saved of the list. */
export const restarted = (
  { savedList, listWasAsked }: Follows,
  changes: readonly TopicChange[] = []
): Follows =>
  newFollows({
    changes,
    isNew: false,
    listWasAsked,
    ...(savedList?.at === undefined ? {} : { savedList }),
  });
export const HIGH = 9_000_000n;
export function remembered(
  savedList = hostList(),
  options: Partial<SessionMailOptions> = {}
): Follows {
  return newFollows({ changes: [], isNew: false, savedList, ...options });
}
export const pageEnded = (state: Follows): Follows => endAsk(pastGaps(state));
export const marks = ({ news }: Follows) =>
  news.map((entry) => (entry.news.listAskIsOver ? "end" : entry.news.listWasAsked && "mark"));
export function signed(changes: readonly TopicChange[] = [], isNew = false): Follows {
  return saved(answer(newFollows({ changes, isNew }), stored()));
}

export type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;
export function knownMail(
  word: Pick<KnownMail, "log_id" | "list_seq"> & Partial<KnownMail>
): KnownMail {
  return {
    state: "known",
    mailbox_id: "m1",
    list_read: true,
    newest: new Map(),
    taken_off: new Map(),
    gaps: false,
    given_again: false,
    replaces_wanted: false,
    list_write: word.list_seq === null ? null : writeOf(word.list_seq, word.log_id),
    ...word,
  };
}
