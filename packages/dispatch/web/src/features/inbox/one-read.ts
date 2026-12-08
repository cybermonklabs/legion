/**
 * The open asks the Inbox lists. The reader's own come from the one read, `GET /api/v1/me/inbox`,
 * as their Reply and Agent rows do (`useInboxThreadRows`) and as the two numbers the Inbox entry
 * adds up (`useNeedsYouCount`, `useUnreadThreadCount`); every other person's come from the read of
 * the open asks, `GET /api/v1/asks/open`, which the page makes only while its filter shows them or
 * once its assignee control has opened, which counts them beside each person.
 */

import { meInboxAsks } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { meInboxQuery, openAsksQuery } from "../../api/queries";
import type { OpenAskRow } from "../../api/types";
import { useIsHuman } from "../../hooks/useIsHuman";
import { isMine, isOwnList } from "./sections";

/** `unlisted` while `asks` holds every person's: one array, so it moves with nothing. */
const NONE_UNLISTED: readonly OpenAskRow[] = [];

/** The open asks the Inbox lists (`useInboxAsks`), and the state of the reads they are drawn
 *  from. */
export interface InboxAsks {
  /** Undefined until every read the list needs has answered. */
  readonly asks: OpenAskRow[] | undefined;
  /** Every other person's open asks that `asks` leaves out, which the assignee control counts
   *  beside each person: none while the selection shows anyone's asks but the reader's own, since
   *  `asks` holds them then, and otherwise those of the read of the open asks that `countOthers`
   *  makes. Undefined until that read has answered. */
  readonly unlisted: readonly OpenAskRow[] | undefined;
  /** Whether a read the list needs has not answered yet: the one read always, and the read of
   *  the open asks while the selection shows anyone's asks but the reader's own. */
  readonly pending: boolean;
  /** Whether one of those reads failed. */
  readonly failed: boolean;
  /** Whether the read of other people's asks failed while the selection needs it. Kept
   *  separate from the one read's refusal, which the thread list also reports
   *  (`InboxThreadRows.refused`). */
  readonly othersFailed: boolean;
  /** When the read `askId` is listed from answered: the one read's time for an ask drawn from it,
   *  the open asks' for every other. A card seeds its thread from its row (`AskCard`'s
   *  `initialThreadUpdatedAt`), and that seed is as old as the read the row came from, not as new
   *  as the other read. */
  readonly updatedAtOf: (askId: string) => number;
}

/**
 * The open asks the Inbox lists for `selection`, the assignees its filter names (empty for
 * nobody): the reader's own from the one read, and - while the selection shows anyone's asks but
 * the reader's own - every other person's from the read of the open asks, each once and none of
 * them the reader's. The read of the open asks is every project's, once, whoever the selection
 * names: the page narrows its rows itself, so a pick of another person asks for nothing new. A
 * write that has just made an ask wait on the reader leaves it in the open asks until that read
 * answers again, and the one read lists it (`patchMeInboxAsks`). The same array while neither
 * read moves, since the motion hold adopts what it is given by identity (`motion-hold.ts`).
 *
 * `countOthers`, false unless the assignee control has opened, makes the read of the open asks
 * while the selection shows the reader's own alone as well, for that control's count beside every
 * other person (`unlisted`): the list holds none of their asks then, and neither waits for that
 * read nor fails with it.
 */
export function useInboxAsks(
  selection: readonly string[],
  viewer: string | undefined,
  countOthers = false
): InboxAsks {
  const human = useIsHuman();
  const own = useQuery({ ...meInboxQuery(), enabled: human });
  // Nobody is "anyone but the reader" until the reader's login resolves.
  const othersShown = viewer !== undefined && !isOwnList(selection, viewer);
  const othersRead = othersShown || countOthers;
  const others = useQuery({ ...openAsksQuery(), enabled: othersRead });
  const answer = own.data;
  const rows = others.data;
  const { ids, mine } = useMemo(() => {
    if (answer === undefined) return { ids: new Set<string>(), mine: undefined };
    const mine = meInboxAsks(answer);
    return { ids: new Set(mine.map((ask) => ask.id)), mine };
  }, [answer]);
  // Every other person's asks the read of the open asks answered, each once and none of them the
  // reader's: held apart from the reader's own, so the own list stays the same array while only
  // the read made for the counts moves.
  const rest = useMemo(
    () =>
      mine === undefined || !othersRead || rows === undefined
        ? undefined
        : rows.filter(
            (ask) =>
              !ids.has(ask.id) && (viewer === undefined || !isMine({ ask, kind: "ask" }, viewer))
          ),
    [ids, mine, othersRead, rows, viewer]
  );
  const listed = useMemo(() => {
    if (!othersShown) return mine;
    return mine === undefined || rest === undefined ? undefined : [...rest, ...mine];
  }, [mine, othersShown, rest]);
  const ownAt = own.dataUpdatedAt;
  const othersAt = others.dataUpdatedAt;
  const updatedAtOf = useCallback(
    (askId: string) => (ids.has(askId) ? ownAt : othersAt),
    [ids, othersAt, ownAt]
  );
  const othersFailed = othersShown && others.isError;
  return {
    asks: listed,
    failed: (human && own.isError) || othersFailed,
    othersFailed,
    pending: (human && own.isPending) || (othersShown && others.isPending),
    unlisted: othersShown ? NONE_UNLISTED : rest,
    updatedAtOf,
  };
}
