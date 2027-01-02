import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useLayoutEffect } from "react";
import type { CredentialRequests } from "../../api/credential-pending";
import { holdFirstScreenWithoutContent } from "../../lib/browser-timings";
import { dangerText, focusVisibleRing } from "../../theme/shell-classes";
import type { InboxAnsweredBy, InboxShow } from "../refs/routes";
import { DONE_WORDS } from "./done-words";
import { EMPTY_ATTRIBUTE } from "./inbox-row";
import { isOwnList } from "./sections";

export const NOTHING_MATCHES_FILTERS = "Nothing matches these filters";

/** What the Inbox says when no band has a row. Where a read that lists the rows failed
 *  (`InboxThreadRows.rowsRead`) it says nothing: that failure's own line stands over the list, and
 *  what the read holds is unknown. Otherwise, Done with a page still to read says only that
 *  nothing in what it has loaded matches, whatever narrowed it: **Show more** stands under the
 *  line, and a match can be on the page behind it. Then typed text comes first: a reader who has
 *  narrowed the list is told why it is empty before anything else is, whatever view, filter or
 *  agent the address also carries. It answers on the words the box searches by rather than on a
 *  non-empty `q`, so an address carrying only spaces narrows nothing and says nothing about it.
 *  A field filter, or an assignee filter on anyone but the reader, comes next, in the words the
 *  app's other lists use for a filtered list, with **Clear filters** under it.
 *  The two assignee lines left differ because only the reader's own list is about them: a cleared
 *  filter is about everyone. Nothing is drawn under the line: the Inbox view lists every thread
 *  the reader has not dismissed, read or not, so no thread waits anywhere else for a line to
 *  point at. */
export function emptyStateMessage({
  agent,
  agentTitle,
  answeredBy,
  credentials,
  failed,
  fields,
  more,
  plans,
  selection,
  show,
  viewer,
  words,
}: {
  agent: string | undefined;
  agentTitle: string | undefined;
  /** Done's **Answered by**, as `?answered_by=` reads: empty is no narrowing. */
  answeredBy: readonly InboxAnsweredBy[];
  credentials: CredentialRequests;
  failed: boolean;
  fields: boolean;
  /** Whether another page of the rows drawn is still to read (`InboxThreadRows.rowsRead`). */
  more: boolean;
  /** The command bar's plans that wait for the reader, undefined until their read answers. */
  plans: readonly unknown[] | undefined;
  /** Who the list is filtered to, as `?assignee=` reads: empty is the cleared filter. */
  selection: readonly string[];
  show: InboxShow;
  viewer: string;
  /** What the search box narrows by, as the list reads it: `searchWords` of the capped `?q=`. */
  words: readonly string[];
}): string | undefined {
  if (failed) return undefined;
  if (show === "done" && more) return DONE_WORDS.emptyLoaded;
  if (words.length > 0) return "Nothing matches this text";
  if (show === "done") {
    return agent !== undefined ||
      fields ||
      answeredBy.length > 0 ||
      (selection.length > 0 && !selection.includes(viewer))
      ? NOTHING_MATCHES_FILTERS
      : DONE_WORDS.empty;
  }
  if (fields || (selection.length > 0 && !isOwnList(selection, viewer))) {
    return NOTHING_MATCHES_FILTERS;
  }
  if (agent !== undefined) return `No open asks from ${agentTitle}`;
  if (credentials.status !== "listed" || credentials.requests.some(awaitsDecision)) {
    return undefined;
  }
  if (plans === undefined || plans.length > 0) return undefined;
  return selection.length === 0 ? "Nothing needs anyone" : "Nothing needs you";
}

/** What the list says where the reader's thread read was refused (`InboxThreadRows.refused`). */
const THREADS_REFUSED_TEXT = "Could not load your replies.";

/**
 * The list's line for a refused thread read (`InboxThreadRows.refused`): wherever the list asks
 * that read, which it does not for a list narrowed to asks (an agent filter, `?section=needs-you`).
 * It is the thread read's own line, not the asks read's. A refused asks read says "Could not load
 * your inbox." in place of the whole Inbox, since no row of it can be drawn; a refused thread read
 * leaves every ask row the asks read gave, so this line stands in the list beside them. `focus`
 * is for where it is the list's only message, in the empty state's place: it then takes the
 * keyboard focus a bar's press that leaves no row hands on (`EMPTY_ATTRIBUTE`, read by
 * `pane-selection.ts`), with the empty state's ring, so the Inbox's keys still work from there.
 */
export function ThreadsRefused({ focus = false }: { focus?: boolean }): ReactNode {
  const focusRing = focus ? ` outline-none focus-visible:ring-2 ${focusVisibleRing}` : "";
  return (
    <p
      {...(focus ? { [EMPTY_ATTRIBUTE]: "" } : {})}
      className={`text-sm ${dangerText}${focusRing}`}
      role="alert"
      tabIndex={focus ? -1 : undefined}
    >
      {THREADS_REFUSED_TEXT}
    </p>
  );
}

/** Inbox owns the settled state. A failure beside a pending read must not end that read's watch. */
export function InboxWithoutFirstScreenContent(): ReactNode {
  useLayoutEffect(() => holdFirstScreenWithoutContent("inbox"), []);
  return null;
}
