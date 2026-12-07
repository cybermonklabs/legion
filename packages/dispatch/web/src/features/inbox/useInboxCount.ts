import { useQuery } from "@tanstack/react-query";

import { inboxQuery, myRepliesCountQuery, whoAmIQuery } from "../../api/queries";
import { useIsHuman } from "../../hooks/useIsHuman";
import { credentialPendingQuery } from "../credentials/pending";
import { useNeedsYouCount } from "./BlockedOnYou";

/** The read of the unread total below, with the one gate both of its readers share. */
function useUnreadThreadRead() {
  return useQuery({ ...myRepliesCountQuery(), enabled: useIsHuman() });
}

/** How many of the Inbox's thread rows are unread: the `total` of
 *  `GET /api/v1/me/replies?kind=reply,agent&limit=1`, which the sidebar's and the compact
 *  header's one Inbox number adds to the work waiting on the reader. One request per page load,
 *  never the Inbox's own unpaged read. The route needs the `person` scope, which a signed-in
 *  browser holds, so nothing without it asks. Undefined until that read answers, and after a
 *  first read that failed. Its own module, so the shell reads it without loading the Inbox. */
export function useUnreadThreadCount(): number | undefined {
  return useUnreadThreadRead().data;
}

/** The one number the Inbox entry carries, wherever it is drawn - the sidebar's rail and the
 *  compact header's link: the work waiting on the reader (open asks whose turn is theirs and
 *  every pending credential request) plus the threads they have not read, both kinds of row
 *  being in the one list now. Each site draws its own badge; the number is this one. It is
 *  undefined while any read it adds up has not answered or has failed (`useNeedsYouCount`,
 *  `useUnreadThreadCount`), and a site then draws the entry without a number: a sum that
 *  counted an unread list as empty would be a number that is not the reader's. */
export function useInboxCount(): number | undefined {
  const waiting = useNeedsYouCount();
  const unread = useUnreadThreadCount();
  return waiting === undefined || unread === undefined ? undefined : waiting + unread;
}

/** Whether the Inbox number is not final yet: true while any read it adds up is being fetched,
 *  its first read and every refetch alike - the asks (`inboxQuery`), the sign-in that says which
 *  of them are the reader's (`whoAmIQuery`), the credential requests (`credentialPendingQuery`)
 *  and the unread total (`useUnreadThreadCount`). Every site that draws the number - the rail's
 *  Inbox link (`Sidebar.tsx`), the compact top bar's badge (`app.tsx`) and the Inbox's phone bar
 *  (`PhoneInboxBar.tsx`) - marks it `data-inbox-count-pending` while this holds, as a Markdown
 *  body is marked `data-markdown-pending` while its formatting is owed, so a reader of the page
 *  can tell a number that may still change from a settled one (the layout rows' settle wait,
 *  `e2e/review-routes.ts`). It is each read's own fetch state, read in the render that reads the
 *  number: the mark is on from the render in which a read will fetch, and goes in the commit
 *  that draws the number the reads answered, with no timer. A read that failed is not fetching,
 *  so it leaves no mark behind. */
export function useInboxCountPending(): boolean {
  const asks = useQuery(inboxQuery()).isFetching;
  const viewer = useQuery(whoAmIQuery()).isFetching;
  const credentials = useQuery(credentialPendingQuery()).isFetching;
  const unread = useUnreadThreadRead().isFetching;
  return asks || viewer || credentials || unread;
}
