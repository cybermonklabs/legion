// The shell's later work (`boot-work.ts`): what the shell mounts and reads as it first commits
// that no route's first screen shows. On most addresses it runs with the shell's first commit. On
// an address whose route holds the boot work as the page starts (the Evals tab's, `main.tsx`), it
// waits until that route's first screen has painted (dispatch://INFRA-2918): the margin's code,
// the code of the parts that load apart from the entry (`later-parts.tsx`), the reference hover
// card's listeners, the recorder of the person's recent items (`features/search/recents.ts`), the
// foot inset's measures, the navigation's reads and the code of the Evals tab's later sections
// that lie below its first screen (`LaterSection`) would all run on the main thread before the
// tab's first render, and none of them draws on its first screen.
import type { QueryClient, QueryKey } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import {
  inboxQuery,
  myRepliesCountQuery,
  prioritySummaryQuery,
  userAgentStateQuery,
} from "../../api/queries";
import { holdBackReads } from "../../api/query-client";
import { credentialPendingQuery } from "../credentials/pending";
import { laterShellWorkHeld, onLaterShellWork } from "./boot-work";
import { preloadLaterParts } from "./later-parts";

/**
 * The shell's later reads, each by its query's key: the reads behind the counts and the lists its
 * navigation draws beside its links (`Sidebar`, `useInboxCount`, `usePinnedAgents`): the asks
 * waiting on the reader and the pending credential requests, the unread threads, the issues and
 * the agents they pinned with their unread replies, and the priorities' faults. No route's first
 * screen waits on one of them; a page that reads one of them itself (the Inbox its asks) reads it
 * under no hold, since only the Evals tab's address takes one.
 */
function laterShellReads(): QueryKey[] {
  return [
    inboxQuery().queryKey,
    credentialPendingQuery().queryKey,
    myRepliesCountQuery().queryKey,
    // The sidebar's pinned issues (`Sidebar.tsx`).
    ["issues", "pinned"],
    userAgentStateQuery().queryKey,
    prioritySummaryQuery().queryKey,
  ];
}

/** Calls `run` once, as soon as no route holds the shell's later work (`laterShellWorkHeld`): at
 *  once where none does now. Answers the call's removal, which leaves `run` uncalled if it has not
 *  run yet. */
export function onceLaterShellWorkGoes(run: () => void): () => void {
  let done = false;
  const check = () => {
    if (done || laterShellWorkHeld()) return;
    done = true;
    stop();
    run();
  };
  const stop = onLaterShellWork(check);
  check();
  return () => {
    done = true;
    stop();
  };
}

/**
 * Holds the shell's later reads of `client` back while a route holds the shell's later work
 * (`laterShellWorkHeld`): each read the shell starts meanwhile asks Dispatch once the route's
 * first screen has painted, and until then stands as a read not answered yet (`holdBackReads`).
 * The page calls it as it starts, before anything reads (`main.tsx`); with no hold standing it
 * does nothing.
 */
export function holdLaterShellReads(client: QueryClient): void {
  if (!laterShellWorkHeld()) return;
  onceLaterShellWorkGoes(holdBackReads(client, { keys: laterShellReads() }));
}

/** Whether no route holds the shell's later work: at once, unless a route held it when the caller
 *  first rendered; then from the moment that route's first screen has painted. Once true it stays
 *  true, whatever holds later. The Evals tab subscribes the narrowing its address sets by this
 *  moment (`useTabScopes`), so that its read runs after the tab's first paint too. */
export function useLaterShellWorkGone(): boolean {
  const [gone, setGone] = useState(() => !laterShellWorkHeld());
  // The hold may have gone between the render and this effect, which then answers it at once.
  useEffect(() => (gone ? undefined : onceLaterShellWorkGoes(() => setGone(true))), [gone]);
  return gone;
}

/**
 * Whether the shell draws its later parts: the ones that show nothing until the reader opens
 * them or moves to a page that has them (the search bar, the Inbox drawer, the keyboard help, the
 * margin, the reference hover card's host, the recorder of recent items and the live views it
 * keeps mounted). From the moment no route holds the shell's later work
 * (`useLaterShellWorkGone`). Once drawn they stay, whatever holds later: each keeps what the
 * reader left in it. As they draw, the shell asks for the code of those that load apart from the
 * entry (`preloadLaterParts`), so it is in before the reader opens one.
 */
export function useLaterShellParts(): boolean {
  const drawn = useLaterShellWorkGone();
  useEffect(() => {
    if (drawn) preloadLaterParts();
  }, [drawn]);
  return drawn;
}
