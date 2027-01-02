import { topicForms } from "@legion/contracts";
import { noLongerFollowed } from "./followed-topics";
import { bound } from "./record-delivery";
import type { Binding, RecordView } from "./records";
import type { TopicChange } from "./records-native";
import {
  claimIn,
  createRemovals,
  type FollowRecords,
  type RemovalHost,
  type Removals,
  savedRemovals,
} from "./removals";
import { savedFollows } from "./saved-follows";

export type NativeRemovalHost = Pick<
  RemovalHost,
  | "dispatch"
  | "followed"
  | "followsBack"
  | "inTurn"
  | "isFollowed"
  | "lastAskAt"
  | "log"
  | "takeOut"
  | "turns"
>;

export interface NativeRemovalRecords
  extends Pick<FollowRecords, "appendIf" | "inOrder" | "now">,
    Pick<RemovalHost, "save" | "signal" | "tell"> {
  readonly binding: Binding;
  readonly opened: RecordView;
  readonly newId: () => string;
  readonly pause: NonNullable<RemovalHost["pause"]>;
  readonly view: () => Promise<RecordView>;
  readonly unfollow: (topics: readonly string[]) => Promise<unknown>;
  readonly handOn: (changes: readonly TopicChange[]) => void;
}

function listedIn(view: RecordView, topics: readonly string[]): readonly string[] {
  const { changes, list } = view.native;
  const listed = new Set([
    ...(list?.topics ?? topics),
    ...(savedFollows(view).state?.topics ?? []),
    ...[...changes.values()].map(({ topic }) => topic),
  ]);
  return topics.filter((topic) => listed.has(topic));
}

export function createNativeRemovals(
  host: NativeRemovalHost,
  records: NativeRemovalRecords
): Removals {
  const { binding, handOn, inOrder, newId, now, opened, pause, save, signal, tell, view } = records;
  const asked = new Set<string>();
  return createRemovals(
    {
      ...host,
      get followsBack() {
        return host.followsBack && bound(host.followsBack, signal);
      },
      sessionID: binding.sessionId,
      now,
      pause,
      save,
      signal,
      tell,
      cleared: async () => undefined,
      claim: (request, isKept = () => false) =>
        inOrder(async () => {
          const before = await view();
          const removal = await claimIn(
            records,
            request,
            savedFollows(before).state,
            undefined,
            isKept,
            (topics) =>
              listedIn(before, topics).map((topic) => ({ id: newId(), topic, kind: "unfollow" }))
          );
          const { changes } = (await view()).native;
          const newest = new Map([...changes.values()].map((change) => [change.topic, change]));
          const waiting = removal.topics.flatMap((topic) => newest.get(topic) ?? []);
          for (const topic of removal.topics) asked.add(topic);
          handOn(waiting.filter(({ kind }) => kind === "unfollow"));
          return removal;
        }),
      async unfollow(topics) {
        const current = await view();
        const followed = new Set(savedFollows(current).state?.topics);
        const left = noLongerFollowed(topics, (topic) => followed.has(topic));
        const newest = new Map(
          [...current.native.changes.values()].map(({ topic, kind }) => [topic, kind])
        );
        const isWaiting = (topic: string): boolean =>
          topicForms(topic).some((form) => newest.get(form) === "unfollow");
        const unasked = left.filter((topic) => !asked.has(topic) && !isWaiting(topic));
        for (const topic of left) asked.add(topic);
        if (unasked.length > 0) await records.unfollow(unasked);
        return unasked.length === 0 && !left.some(isWaiting) ? "committed" : "unanswered";
      },
    },
    savedRemovals(opened)
  );
}
