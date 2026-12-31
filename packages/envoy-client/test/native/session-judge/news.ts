import { isOwnName } from "./context";
import { ELSEWHERE, type Host, newestOf, removedBy } from "./host";
import type { SessionNews, TopicChange } from "./types";

const isMarkedFollow = ({ kind, wasFollowed }: TopicChange): boolean =>
  kind === "follow" && wasFollowed === true;

const isMarked = (changes: readonly TopicChange[], topic: string): boolean =>
  changes.some((word) => word.topic === topic && isMarkedFollow(word));

/** @internal What one save tells the host of its topics has to fit the list that it saves with it and the changes that are
 * still without an answer. */
export function newsFaults(
  before: Host,
  news: SessionNews,
  after: Host,
  {
    asked = after.changes,
    toldOff = new Set(),
    adopted = [asked],
    wasOff = new Set(),
    wasOn = new Set(),
    later = [],
    isAddBack = true,
    promised = new Set(),
  }: {
    readonly asked?: Host["changes"];
    readonly toldOff?: ReadonlySet<string>;
    readonly adopted?: readonly Host["changes"][];
    readonly wasOff?: ReadonlySet<string>;
    readonly wasOn?: ReadonlySet<string>;
    readonly later?: readonly string[];
    readonly isAddBack?: boolean;
    readonly promised?: ReadonlySet<string>;
  } = {}
): readonly string[] {
  const faults: string[] = [];
  const list = new Set(after.topics);
  const isSameStay = news.list === undefined || before.at?.cameBy === news.list.at.cameBy;
  const known = isSameStay ? before.topics : [];
  const settled = [...(news.changes ?? []), ...before.changes].filter(({ id }) =>
    news.answered.includes(id)
  );
  const removed = removedBy(news);
  const answered = newestOf(settled.filter(({ topic }) => !removed.has(topic)));
  const refused = new Set(news.refused.map(({ topic }) => topic));
  const off = new Set(news.takenOff.map(({ topic }) => topic));
  const on = new Set(news.takenOn.map(({ topic }) => topic));
  if (settled.some((word) => removed.has(word.topic) && !isMarkedFollow(word)))
    faults.push("removals: a removal by the service ends a change that the host made anew");
  if ([...removed].some((topic) => news.list?.topics.includes(topic)))
    faults.push("removals: a topic is taken off by the service, and stands in the list");
  for (const [topic, kind] of answered) {
    if (isOwnName(topic)) continue;
    if (kind === "follow" ? !list.has(topic) && !refused.has(topic) : list.has(topic)) {
      faults.push("follows: a change has its answer, and the list of the service does not show it");
    }
  }
  if ([...on, ...off].some(isOwnName))
    faults.push("follows: the host hears that one of its own names is taken on or off");
  const isExplained = (topic: string, kind: TopicChange["kind"]) =>
    later.includes(topic) ||
    adopted.every(
      (changes) =>
        newestOf(after.changes.filter(({ id }) => changes.some((word) => word.id === id))).get(
          topic
        ) === kind
    );
  for (const { topic, reason } of news.takenOff) {
    if (reason !== ELSEWHERE) continue;
    if (list.has(topic) || isExplained(topic, "unfollow"))
      faults.push("follows: a topic is told as taken off, and the list or the host explains it");
    if (!known.includes(topic) && !wasOn.has(topic) && !promised.has(topic))
      faults.push("follows: a topic is taken off that the saved list did not have");
  }
  if (
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === ELSEWHERE && known.includes(topic) && list.has(topic) && !wasOff.has(topic)
    )
  )
    faults.push("follows: a topic is taken on that the saved list had already");
  const wishes = newestOf(asked.filter(({ id }) => !news.answered.includes(id)));
  if ([...on].some((topic) => !list.has(topic) && wishes.get(topic) !== "follow")) {
    faults.push("follows: a topic is taken on that is not followed, and does not go out again");
  }
  if (
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === ELSEWHERE &&
        !isMarked(before.changes, topic) &&
        list.has(topic) &&
        isExplained(topic, "follow")
    )
  )
    faults.push("follows: a topic is told as taken on, and the host explains it");
  if (
    news.list !== undefined &&
    !isAddBack &&
    news.takenOn.some(({ topic, reason }) => reason === ELSEWHERE && !list.has(topic))
  )
    faults.push(
      "follows: a topic is told as taken on that the list lacks, and nothing adds it back"
    );
  if ([...on].some((topic) => off.has(topic))) {
    faults.push("follows: one save takes a topic on and off");
  }
  if (
    (before.at === undefined || !isSameStay) &&
    !before.isGone &&
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === ELSEWHERE && !isMarked(before.changes, topic) && !toldOff.has(topic)
    )
  ) {
    faults.push("follows: a topic is taken on without a saved list or a marked waiting follow");
  }
  if (news.list === undefined) return faults;
  const words = [before.changes, after.changes, ...adopted].flat();
  const isOwnWord = (topic: string, kind?: TopicChange["kind"]) =>
    words.some((word) => word.topic === topic && (kind === undefined || word.kind === kind));
  if (
    isSameStay &&
    [...wasOff].some((topic) => list.has(topic) && !on.has(topic) && !isOwnWord(topic))
  )
    faults.push("follows: a topic was off the list for a time, and the host does not hear of it");
  const isTold = (topic: string) =>
    later.includes(topic) || [answered, refused, off, on].some((told) => told.has(topic));
  if (
    [...known, ...wasOn, ...promised].some(
      (topic) => !list.has(topic) && !isTold(topic) && !isOwnWord(topic, "unfollow")
    )
  ) {
    faults.push("follows: a topic leaves the list, and the host does not hear of it");
  }
  const isNew = (topic: string) =>
    !before.topics.includes(topic) && !isTold(topic) && !isOwnWord(topic, "follow");
  if (before.at !== undefined && isSameStay && after.topics.some(isNew)) {
    faults.push("follows: a topic comes into the list, and the host does not hear of it");
  }
  return faults;
}
