import { useQueries } from "@tanstack/react-query";
import { useMemo } from "react";

import { linkedAsks } from "../../../inbox/check-ins/check-in-report";
import { useLoadedEngine } from "../../../refs/parsed-references";
import { askReferenceQuery } from "../../../refs/reference-target";

/** The questions each From you item links (`linkedAsks`), and the states of those the reader sees,
 *  by their ids; a question not read, or hidden from the reader, has none. */
export interface LinkedAsks {
  readonly links: ReadonlyMap<string, readonly string[]>;
  readonly states: ReadonlyMap<string, string>;
}

/** How a From you item's questions ended: "answered" or "resolved" where the reader sees every one
 *  of them so; none for an item that links none, or one that is open, not read or hidden. */
export function itemEnded(
  item: string,
  asks: LinkedAsks | undefined
): "answered" | "resolved" | undefined {
  const states = (asks?.links.get(item) ?? []).map((id) => asks?.states.get(id));
  if (states.length === 0 || !states.every((state) => state === "answered" || state === "resolved"))
    return undefined;
  return states.every((state) => state === "resolved") ? "resolved" : "answered";
}

/**
 * The questions that the From you items link and their states. The pane reads each question
 * (`read`), with the query and cache of its link; a row reads none and takes the states already
 * held: the pane's reads, then the Inbox's own asks (`held`).
 */
export function useLinkedAsks(
  fromYou: readonly string[] | undefined,
  read: boolean,
  held?: ReadonlyMap<string, string>
): LinkedAsks {
  const { engine } = useLoadedEngine();
  const links = useMemo(
    () =>
      new Map(
        (fromYou ?? []).map((item) => [item, engine === undefined ? [] : linkedAsks(engine, item)])
      ),
    [engine, fromYou]
  );
  const ids = useMemo(() => [...new Set([...links.values()].flat())], [links]);
  const reads = useQueries({
    queries: ids.map((id) => ({ ...askReferenceQuery(id), enabled: read })),
  });
  return {
    links,
    states: new Map(
      ids.flatMap((id, index): [string, string][] => {
        const state = reads[index]?.data?.ask.state ?? held?.get(id);
        return state === undefined ? [] : [[id, state]];
      })
    ),
  };
}
