import type { Follows } from "./follows";
import { chain, type PendingChange, wordsOnceSaved } from "./session-changes";
import { isAnswerBeingSaved, type TopicChange } from "./session-news";
import type { Session, SessionEvent } from "./session-state";

type Waiting = Pick<Session, "follows" | "changeSince">;

export const unanswered = (follows: Follows, word: PendingChange): readonly string[] =>
  chain(word)
    .map(({ id }) => id)
    .filter((id) => !isAnswerBeingSaved(follows, id));

function saidIn(event: SessionEvent): readonly TopicChange[] {
  if (event.kind === "changes") return event.changes;
  return event.kind === "whole" && event.words !== "not-known" ? event.words : [];
}

/** @internal Since when each change waits for its answer, in the order in which the host said them. */
export function waitsSince(
  { follows, changeSince }: Waiting,
  event: SessionEvent,
  now: number
): Session["changeSince"] {
  const open = new Set([...follows.changes.values()].flatMap((word) => unanswered(follows, word)));
  const ids = new Set([...changeSince.keys(), ...saidIn(event).map(({ id }) => id), ...open]);
  return new Map(
    [...ids].filter((id) => open.has(id)).map((id) => [id, changeSince.get(id) ?? now])
  );
}

/** @internal In the host's order, except that no word of a topic comes before an older one of the same topic. */
export function unansweredChanges({ follows, changeSince }: Waiting): readonly TopicChange[] {
  const place = new Map([...changeSince.keys()].map((id, at) => [id, at]));
  const placeOf = ({ id }: { readonly id: string }) => place.get(id) ?? Infinity;
  return [...follows.changes.keys()]
    .flatMap((topic) =>
      wordsOnceSaved(follows, topic).map((word, at, words) => ({
        change: { ...word, topic },
        at: Math.min(...words.slice(at).map(placeOf)),
      }))
    )
    .sort((one, other) => one.at - other.at || 0)
    .map(({ change }) => change);
}
