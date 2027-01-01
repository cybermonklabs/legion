import { useState } from "react";
import { useUserPreference } from "../../hooks/userPreference";
import type { InboxGroupBy } from "../refs/routes";
import { DEFAULT_FOLDED_GROUPS } from "./grouping";

type FoldedByGrouping = Partial<Record<InboxGroupBy, readonly string[]>>;

function readFolded(stored: string | null): FoldedByGrouping {
  if (stored === null) return {};
  try {
    const parsed: unknown = JSON.parse(stored);
    if (parsed === null || typeof parsed !== "object") return {};
    const folded: FoldedByGrouping = {};
    for (const [grouping, keys] of Object.entries(parsed)) {
      if (Array.isArray(keys)) {
        folded[grouping as InboxGroupBy] = keys.filter((key) => typeof key === "string");
      }
    }
    return folded;
  } catch {
    return {};
  }
}

export interface FoldedGroups {
  readonly folded: ReadonlySet<string>;
  readonly openFoldedBand: (key: string) => void;
  readonly toggleFold: (key: string) => void;
}

export function useFoldedGroups(by: InboxGroupBy): FoldedGroups {
  const [stored, setStored] = useUserPreference<FoldedByGrouping>(
    "inbox.folded-groups",
    readFolded,
    (value) => JSON.stringify(value)
  );
  const [openedHere, setOpenedHere] = useState<ReadonlySet<string>>(() => new Set());
  const kept = new Set(stored[by] ?? DEFAULT_FOLDED_GROUPS);
  const folded =
    openedHere.size === 0 ? kept : new Set([...kept].filter((key) => !openedHere.has(key)));
  const toggleFold = (key: string): void => {
    const shut = !folded.has(key);
    if (shut && openedHere.has(key)) {
      setOpenedHere(new Set([...openedHere].filter((opened) => opened !== key)));
    }
    const next = new Set(stored[by] ?? DEFAULT_FOLDED_GROUPS);
    if (shut) next.add(key);
    else next.delete(key);
    setStored({ ...stored, [by]: [...next] });
  };
  const openFoldedBand = (key: string): void => {
    if (folded.has(key)) setOpenedHere((current) => new Set(current).add(key));
  };
  return { folded, openFoldedBand, toggleFold };
}
