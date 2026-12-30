import type { SessionNews, TopicChange } from "./types";
import { ELSEWHERE, type Host, newestOf, removedBy } from "./host";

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
  }: { readonly asked?: Host["changes"]; readonly toldOff?: ReadonlySet<string> } = {}
): readonly string[] {
  const faults: string[] = [];
  const list = new Set(after.topics);
  const waits = newestOf(after.changes);
  const words = [...(news.changes ?? []), ...before.changes].filter(({ id }) =>
    news.answered.includes(id)
  );
  const removed = removedBy(news);
  const answered = newestOf(words.filter(({ topic }) => !removed.has(topic)));
  const refused = new Set(news.refused.map(({ topic }) => topic));
  const off = new Set(news.takenOff.map(({ topic }) => topic));
  const on = new Set(news.takenOn.map(({ topic }) => topic));
  if (words.some((word) => removed.has(word.topic) && !isMarkedFollow(word)))
    faults.push("removals: a removal by the service ends a change that the host made anew");
  if ([...removed].some((topic) => news.list?.topics.includes(topic)))
    faults.push("removals: a topic is taken off by the service, and stands in the list");
  for (const [topic, kind] of answered) {
    if (kind === "follow" ? !list.has(topic) && !refused.has(topic) : list.has(topic)) {
      faults.push("follows: a change has its answer, and the list of the service does not show it");
    }
  }
  for (const { topic, reason } of news.takenOff) {
    if (reason !== ELSEWHERE) continue;
    if (waits.get(topic) === "follow" || list.has(topic))
      faults.push("follows: a topic is taken off that is followed, or that goes out again");
    if (!before.topics.includes(topic))
      faults.push("follows: a topic is taken off that the saved list did not have");
  }
  if (
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === ELSEWHERE && before.topics.includes(topic) && list.has(topic)
    )
  )
    faults.push("follows: a topic is taken on that the saved list had already");
  const wishes = newestOf(asked.filter(({ id }) => !news.answered.includes(id)));
  if ([...on].some((topic) => !list.has(topic) && wishes.get(topic) !== "follow")) {
    faults.push("follows: a topic is taken on that is not followed, and does not go out again");
  }
  if ([...on].some((topic) => off.has(topic))) {
    faults.push("follows: one save takes a topic on and off");
  }
  if (
    before.at === undefined &&
    news.takenOn.some(
      ({ topic, reason }) =>
        reason === ELSEWHERE && !isMarked(before.changes, topic) && !toldOff.has(topic)
    )
  ) {
    faults.push("follows: a topic is taken on without a saved list or a marked waiting follow");
  }
  if (news.list === undefined) return faults;
  const isTold = (topic: string) =>
    [answered, refused, off, on, waits].some((words) => words.has(topic));
  if (before.topics.some((topic) => !list.has(topic) && !isTold(topic))) {
    faults.push("follows: a topic leaves the list, and the host does not hear of it");
  }
  const isNew = (topic: string) => !before.topics.includes(topic) && !isTold(topic);
  if (before.at !== undefined && after.topics.some(isNew)) {
    faults.push("follows: a topic comes into the list, and the host does not hear of it");
  }
  return faults;
}
