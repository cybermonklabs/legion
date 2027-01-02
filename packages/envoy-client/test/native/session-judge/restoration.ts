import type { SessionList } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Host } from "./host";
import { atOf, isAt, type ListAt, type SessionNews, type SessionRequest } from "./types";

export interface ListObservation {
  readonly call: number;
  readonly request: Extract<SessionRequest, { verb: "list" }>["request"];
  readonly list: SessionList;
  readonly host: Pick<Host, "at" | "changes" | "topics" | "isAsked">;
  readonly needsStart: boolean;
  readonly wasSaved: boolean;
  /** @internal The topics whose removal the host had heard of when the list was taken in. */
  readonly told: readonly string[];
  /** @internal The host did not know its list: the one of the service stands, and nothing is added back. */
  readonly isUnknown: boolean;
  /** @internal The first answer to a program without a saved list and without a mark: it tells the host that the service knew one. */
  readonly saysKnown: boolean;
}

export const startOwed = (facts: Facts): boolean =>
  facts.storedList?.rights !== facts.rights || needsStart(facts);

/** @internal Whether a sign-in is owed for another reason than new rights. */
export function needsStart(facts: Facts): boolean {
  const stored = facts.storedList;
  return (
    stored === undefined ||
    (facts.noList !== undefined && facts.noList > stored.call) ||
    (facts.startNeededAfter !== undefined && facts.startNeededAfter >= stored.call) ||
    (facts.logHeard !== undefined && facts.logHeard !== stored.list.log_id)
  );
}

/** @internal The saved list counts as it will stand once the waiting saves are through. */
export function savedSoon<T extends Pick<Host, "at" | "topics">>(
  { expected }: Pick<Facts, "expected">,
  host: T
): T {
  const last = expected.at(-1);
  if (last === undefined) return host;
  const { logId, listSeq, write, cameBy, topics } = last;
  const at = { logId, listSeq, write, ...(cameBy === undefined ? {} : { cameBy }) };
  return { ...host, at, topics };
}

/** @internal A list of another stay on the path proves nothing about the saved one. */
export const isOfOtherStay = (at: ListAt | undefined, { came_by }: SessionList): boolean =>
  at !== undefined && at.cameBy !== came_by;

/** @internal Whether the answer to this request asks for what the host alone has: after a loss, or at a marked start. */
export function addsBack({
  request,
  list,
  host,
}: Pick<ListObservation, "request" | "list" | "host">): boolean {
  if ("end" in request) return false;
  const { base, start, whole } = request;
  const isOtherLog = base?.log_id !== list.log_id;
  const isOther = isOtherLog || isOfOtherStay(host.at, list);
  const isLower = !isOtherLog && base !== null && base.list_seq > list.list_seq;
  return isLower || (isOther && (whole || (start && host.isAsked)));
}

export function restoredTopics({
  request,
  list,
  host,
  wasSaved,
  told,
  isUnknown,
}: ListObservation): readonly string[] {
  if (wasSaved || isUnknown || "end" in request || !addsBack({ request, list, host })) return [];
  const removed = new Set([...told, ...[...list.taken_off.values()].flat()]);
  const newest = new Map(host.changes.map((word) => [word.topic, word]));
  return [...newest.values()]
    .filter(
      (word) =>
        word.kind === "follow" &&
        !list.topics.includes(word.topic) &&
        !removed.has(word.topic) &&
        (word.wasFollowed || (!isOfOtherStay(host.at, list) && host.topics.includes(word.topic)))
    )
    .map(({ topic }) => topic);
}

export const isWordUnsaved = ({ saysKnown, wasSaved }: ListObservation): boolean =>
  saysKnown && !wasSaved;

/** @internal Whether the next list waits until the host has saved this answer. */
export const holdsSignIn = (observation: ListObservation): boolean =>
  isWordUnsaved(observation) || restoredTopics(observation).length > 0;

export function matches(news: SessionNews, observation: ListObservation): boolean {
  return isAt(news.list?.at, atOf(observation.list));
}

/** @internal Where the host has saved this very list already, the notice of its restored topics comes without it. */
export function tellsRestored(news: SessionNews, observation: ListObservation): boolean {
  const topics = restoredTopics(observation);
  return (
    news.list === undefined &&
    topics.length > 0 &&
    topics.every((topic) => news.takenOn.some((word) => word.topic === topic))
  );
}

export function restorationFaults(
  observations: readonly ListObservation[],
  news: SessionNews,
  before: Host
): readonly string[] {
  const faults: string[] = [];
  const needed = new Set(observations.filter((one) => matches(news, one)).flatMap(restoredTopics));
  if ([...needed].some((topic) => !news.takenOn.some((word) => word.topic === topic)))
    faults.push("follows: a restored topic is saved without its notice");
  if (
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === "changed_elsewhere" &&
        !news.list?.topics.includes(topic) &&
        !before.changes.some(
          (word) => word.topic === topic && word.kind === "follow" && word.wasFollowed
        ) &&
        !before.topics.includes(topic)
    )
  )
    faults.push("follows: a restored topic is told again without new restoration evidence");
  return faults;
}
