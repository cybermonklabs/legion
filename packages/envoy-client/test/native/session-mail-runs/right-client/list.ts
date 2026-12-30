import { decodeSessionListAnswer, encodeSessionListRequest } from "@legion/contracts/envoy-native";
import type { ListAt, TopicChange } from "../client";
import {
  hasCome,
  isFree,
  isTaken,
  noTrouble,
  nowOf,
  refusedBy,
  requestId,
  send,
  trouble,
} from "./lanes";
import { hearResult, tooLarge } from "./recovery";
import { isHeldBySave } from "./saves";
import type { Client, Try, Waiting } from "./state";
import type { Carried } from "./topics";

const TEN_MINUTES_MS = 600_000;

/** Whether a sign-in has to be stored before the next read. */
export function isSigningIn({ list }: Client): boolean {
  return (
    list.owesStart ||
    list.owesRights ||
    list.holdsReads ||
    list.recovery !== undefined ||
    list.heardLog !== undefined
  );
}

/** A heartbeat or a live copy names the log. Another one than the list's own needs a new sign-in. */
export function hearLog({ list }: Client, logId: string): void {
  if (list.at === undefined || list.at.logId === logId || list.pastLogs.has(logId)) return;
  list.heardLog = logId;
}

interface Next {
  readonly isStart: boolean;
  readonly isWhole: boolean;
  readonly isPassive: boolean;
  readonly base: ListAt | undefined;
  readonly add: readonly string[];
  readonly remove: readonly string[];
  readonly ids: readonly string[];
  readonly words: readonly string[];
}

const NOTHING = { isWhole: false, isPassive: false, add: [], remove: [], ids: [], words: [] };

function newestWords(client: Client): Waiting[] {
  const { changes, removals, laterUntil } = client.list;
  return changes.filter((one, i) => {
    const { topic, kind } = one.change;
    if (one.isSettled || !hasCome(client, laterUntil.get(topic) ?? 0)) return false;
    if (changes.slice(i + 1).some((later) => later.change.topic === topic)) return false;
    const removal = removals.get(topic);
    return kind === "unfollow" || removal === undefined || removal.savedAt !== undefined;
  });
}

function nextChanges(client: Client): Waiting[] {
  const { list } = client;
  const ready = newestWords(client);
  const alone = ready.filter(({ change }) => list.alone.includes(change.id));
  if (alone.length === 0) return ready;
  const ends = ready.filter(({ change }) => change.kind === "unfollow");
  return ends.length > 0 ? ends : alone.slice(0, 1);
}

function changeText(changes: readonly Waiting[], kind: TopicChange["kind"]): string[] {
  return changes.filter(({ change }) => change.kind === kind).map(({ change }) => change.topic);
}

function nextList(client: Client): Next | undefined {
  const { list, flaw } = client;
  if (list.isReopened) {
    return { ...NOTHING, isStart: true, isWhole: true, base: list.base, add: list.topics ?? [] };
  }
  if (list.isAsking || isHeldBySave(client)) return undefined;
  const { recovery } = list;
  if (recovery !== undefined) {
    if (recovery.topics === undefined) return undefined;
    const add = flaw === "sends an empty whole list" ? [] : recovery.topics;
    const ids = list.changes.filter(({ change }) => add.includes(change.topic));
    const known = ids.map(({ change }) => change.id);
    return { ...NOTHING, isStart: true, isWhole: true, base: recovery.base, add, ids: known };
  }
  const isStart = list.owesStart || list.heardLog !== undefined;
  const base = list.heardLog === undefined ? list.base : undefined;
  if (isStart || list.owesRights) {
    const isFirst = list.lastAnswerAt === 0 && list.topics !== undefined;
    if (flaw === "sends the whole list at each start" && isFirst) {
      return { ...NOTHING, isStart, isWhole: true, base, add: list.topics ?? [] };
    }
    if (flaw !== "sends the change with the sign-in") return { ...NOTHING, isStart, base };
  }
  const changes = flaw === "sends no change" ? [] : nextChanges(client);
  const words = [...list.words];
  const isMismatch = list.context !== undefined && list.context !== client.rights.context;
  if (changes.length > 0 || words.length > 0) {
    if (isMismatch && !isStart) return { ...NOTHING, isStart: false, isPassive: true, base };
    const [add, remove] = [changeText(changes, "follow"), changeText(changes, "unfollow")];
    const ids = changes.map(({ change }) => change.id);
    return { isStart, isWhole: false, isPassive: false, base, add, remove, ids, words };
  }
  if (isStart || list.owesRights) return { ...NOTHING, isStart, base };
  if (!isMismatch && list.above !== undefined) {
    return { ...NOTHING, isStart: false, base: list.above, add: list.topics ?? [] };
  }
  if (!isMismatch) return list.isWanted ? { ...NOTHING, isStart: false, base } : undefined;
  const stored = list.passiveStoredAt.get(list.context ?? "");
  const due = Math.max(list.passiveNotBefore, stored === undefined ? 0 : stored + TEN_MINUTES_MS);
  return hasCome(client, due) ? { ...NOTHING, isStart: false, isPassive: true, base } : undefined;
}

export function listOn(client: Client, pump: () => void): void {
  const { list, lanes, start } = client;
  if (client.connection === undefined) return;
  if (client.closing !== undefined && !list.isReopened) return;
  if (lanes.list.open !== undefined || !isFree(client, lanes.list)) return;
  const next = nextList(client);
  if (next === undefined) return;
  if (list.heardLog !== undefined) list.isCallOpen = false;
  list.isReopened = false;
  const id = requestId(client);
  const { base } = next;
  const isNamed = next.isStart && client.flaw !== "signs in without the word start";
  const body = encodeSessionListRequest({
    request_id: id,
    start: isNamed,
    base: base === undefined ? null : { log_id: base.logId, list_seq: base.listSeq },
    add: next.add,
    remove: next.remove,
    whole: next.isWhole,
    saved: next.words,
    new_session: list.isNew,
    ...(isNamed ? { presence: start.presence } : {}),
    ...(isNamed && start.pathChangeSaved !== undefined
      ? { path_change_saved: start.pathChangeSaved }
      : {}),
  });
  const carried: Carried = {
    isWhole: next.isWhole,
    isStart: next.isStart,
    base,
    topics: new Set([...next.add, ...next.remove]),
    ids: new Set(next.ids),
    added: new Set(next.add),
    words: new Set(next.words),
    at: nowOf(client),
  };
  list.calls += list.isCallOpen ? 0 : 1;
  list.isCallOpen = true;
  const call = list.calls;
  const adds = new Set(next.add);
  const context = list.context;
  const hear = (text: string, sent: Try): boolean => {
    list.starts.delete(sent);
    if (client.closing?.hasGoneOut || list.calls !== call || !list.isCallOpen) return true;
    return hearList(client, text, carried, next.isPassive ? context : undefined);
  };
  list.adding = new Set([...list.adding, ...adds]);
  const sent = send(client, lanes.list, body, id, { takesLate: true, pump, trouble: "list" }, hear);
  if (sent !== undefined && next.isStart) list.starts.add(sent);
}

function hearList(
  client: Client,
  text: string,
  carried: Carried,
  passiveFor: string | undefined
): boolean {
  const { list, lanes } = client;
  let answer: ReturnType<typeof decodeSessionListAnswer>;
  try {
    answer = decodeSessionListAnswer(text);
  } catch {
    trouble(client, "list");
    return false;
  }
  if ("refusal" in answer) {
    if (answer.refusal.code === "list_too_large") tooLarge(client, carried);
    else {
      refusedBy(client, lanes.list, answer.refusal);
      trouble(client, "list");
    }
    return true;
  }
  isTaken(client, lanes.list);
  noTrouble(client, "list");
  list.isCallOpen = false;
  list.adding = new Set();
  list.starts.clear();
  lanes.list.open = undefined;
  list.lastAnswerAt = nowOf(client);
  hearResult(client, answer.result, carried, passiveFor);
  return true;
}
