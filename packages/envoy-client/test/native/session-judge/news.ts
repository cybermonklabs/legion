import type { SessionNews, TopicChange } from "./types";
import type { Host } from "./host";

export const newestOf = (
  changes: readonly TopicChange[]
): ReadonlyMap<string, TopicChange["kind"]> =>
  new Map(changes.map(({ topic, kind }) => [topic, kind]));

const isMarked = (changes: readonly TopicChange[], topic: string): boolean =>
  changes.some((word) => word.topic === topic && word.kind === "follow" && word.wasFollowed);

/** @internal What one save tells the host of its topics has to fit the list that it saves with it and the changes that are
 * still without an answer. */
export function newsFaults(before: Host, news: SessionNews, after: Host): readonly string[] {
  const faults: string[] = [];
  const list = new Set(after.topics);
  const waits = newestOf(after.changes);
  const answered = newestOf(
    [...(news.changes ?? []), ...before.changes].filter(({ id }) => news.answered.includes(id))
  );
  const refused = new Set(news.refused.map(({ topic }) => topic));
  const off = new Set(news.takenOff.map(({ topic }) => topic));
  const on = new Set(news.takenOn.map(({ topic }) => topic));
  for (const [topic, kind] of answered) {
    if (kind === "follow" ? !list.has(topic) && !refused.has(topic) : list.has(topic)) {
      faults.push("follows: a change has its answer, and the list of the service does not show it");
    }
  }
  for (const { topic, reason } of news.takenOff) {
    if (waits.get(topic) === "follow" || (reason === "changed_elsewhere" && list.has(topic))) {
      faults.push("follows: a topic is taken off that is followed, or that goes out again");
    }
  }
  if ([...on].some((topic) => !list.has(topic) && waits.get(topic) !== "follow")) {
    faults.push("follows: a topic is taken on that is not followed, and does not go out again");
  }
  if ([...on].some((topic) => off.has(topic))) {
    faults.push("follows: one save takes a topic on and off");
  }
  if (
    before.at === undefined &&
    news.takenOn.some(
      ({ topic, reason }) => reason === "changed_elsewhere" && !isMarked(before.changes, topic)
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
