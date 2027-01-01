import type { UseQueryResult } from "@tanstack/react-query";
import { createContext, useMemo, useState } from "react";

import { isMissingOrForbidden } from "../../api/client";
import type { Ask, AskRead } from "../../api/types";
import type { ReadHold } from "../writes/read-hold";

export interface ListedRead {
  readonly data: AskRead | undefined;
  readonly hold: ReadHold | undefined;
  readonly landing: number;
}

export const ListedReadContext = createContext<ListedRead | undefined>(undefined);

function askVersion(
  ask: Pick<
    Ask,
    "answer" | "edited_at" | "multiple" | "options" | "question" | "revision" | "state"
  >
): string {
  return JSON.stringify([
    ask.state,
    ask.edited_at ?? null,
    ask.revision ?? null,
    ask.answer?.at ?? null,
    ask.question,
    (ask.options ?? []).map((option) => option.label),
    ask.multiple ?? false,
  ]);
}

export function useListedRead(
  read: UseQueryResult<AskRead, Error>,
  listed: AskRead | undefined
): ListedRead {
  const [refusedAt, setRefusedAt] = useState<number | undefined>(undefined);
  const [pressed, setPressed] = useState(false);
  const [landing, setLanding] = useState<{ count: number; from: string | undefined }>({
    count: 0,
    from: undefined,
  });
  const refusing = isMissingOrForbidden(read.failureReason) || isMissingOrForbidden(read.error);
  if (refusing && refusedAt !== read.dataUpdatedAt) setRefusedAt(read.dataUpdatedAt);
  const refused = refusing || (refusedAt !== undefined && read.dataUpdatedAt <= refusedAt);
  const copy = read.data === undefined && !refused ? listed : undefined;
  const provisional = copy !== undefined;
  const from = copy === undefined ? undefined : askVersion(copy.ask);
  if (from !== undefined && from !== landing.from) {
    setLanding({ count: landing.count, from });
  } else if (landing.from !== undefined && (refused || read.data !== undefined)) {
    const changed = read.data !== undefined && askVersion(read.data.ask) !== landing.from;
    setLanding({ count: landing.count + (changed ? 1 : 0), from: undefined });
  }
  if (!provisional && pressed) setPressed(false);
  const hold = useMemo(
    () => (provisional ? { press: () => setPressed(true), pressed } : undefined),
    [pressed, provisional]
  );
  return { data: read.data ?? copy, hold, landing: landing.count };
}
