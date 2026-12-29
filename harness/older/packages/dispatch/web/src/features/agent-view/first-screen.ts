import { useMemo, useState } from "react";

import { FIRST_CARDS } from "../../lib/near-cards";
import { type KeyedMessage, messageKey } from "./dispatch-marks";
import type { LivePlace } from "./live-views";

export function firstScreenStart(
  keys: readonly string[],
  place: LivePlace | null,
  turns = FIRST_CARDS
): number {
  let start = Math.max(0, keys.length - turns);
  if (place !== null) {
    const at = keys.findIndex((key) => key === place.id || key === place.dispatchTurn);
    if (at >= 0 && at < start) start = at;
  }
  return start;
}

export interface FirstScreen<T> {
  readonly messages: readonly T[];
  readonly revealed: ReadonlySet<string> | undefined;
  readonly showRest: (() => void) | undefined;
}

export function useFirstScreen<T extends KeyedMessage>(
  messages: readonly T[],
  replayed: boolean,
  place: LivePlace | null
): FirstScreen<T> {
  const [from, setFrom] = useState<string | null | undefined>(undefined);
  const [revealed, setRevealed] = useState<ReadonlySet<string> | undefined>(undefined);
  let decided = from;
  if (decided === undefined && replayed) {
    const start = firstScreenStart(messages.map(messageKey), place);
    const first = messages[start];
    decided = start === 0 || first === undefined ? null : messageKey(first);
    setFrom(decided);
  }
  const start =
    typeof decided === "string"
      ? messages.findIndex((message) => messageKey(message) === decided)
      : -1;
  const shown = useMemo(() => (start > 0 ? messages.slice(start) : messages), [messages, start]);
  const showRest = useMemo(
    () =>
      start > 0
        ? () => {
            setRevealed(new Set(messages.slice(0, start).map(messageKey)));
            setFrom(null);
          }
        : undefined,
    [messages, start]
  );
  return { messages: shown, revealed, showRest };
}
