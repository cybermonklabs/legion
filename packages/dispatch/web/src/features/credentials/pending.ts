import { hashKey, type QueryClient, type UseQueryResult, useQuery } from "@tanstack/react-query";

import { ApiError } from "../../api/client";
import { type LiveList, projectedReadQuery, useListView } from "../../api/live-list-projection";
import { standsFailed } from "../../api/read-failure";
import type { CredentialPendingResponse, CredentialPendingRow } from "../../api/types";

/** The reader's own credential requests as a list view: the `credential_requests`
 *  view, which Dispatch keeps current from its broker reader - every 15 s, and at once after a
 *  decision or a dismissal through Dispatch - projected into the read every credential reader
 *  draws (`credentialPendingQuery`). Its body's `pending` is `null` on a Dispatch with no secrets
 *  broker, and so is the read. A broker Dispatch could not read (`broker: "unavailable"`) fails
 *  the read as the route answers it (503 `AGENT_SECRETS_UNAVAILABLE`): a read that already listed
 *  the requests keeps them, as the view's body does, and a first read has none to show. A process
 *  that refuses the view - one of an older build, which does not serve it, or Dispatch, which
 *  could not answer it - has the route (`GET /api/v1/credential-requests?approver=me`) read once
 *  for each run of refusals in a row, whatever their codes, which the view's next frame ends; the
 *  read fails from the refusal until that frame, holding the route's rows, which the Inbox lists
 *  marked as not current (`CredentialRequests.current`). */
const credentialRequestsList: LiveList<"pending", CredentialPendingResponse | null> = {
  view: { kind: "credential_requests" },
  list: "pending",
  bodyQuery: { queryKey: ["live", "credential_requests"] },
  readQuery: { queryKey: ["credential-pending"] },
  toRead: (body, rows) => {
    if (body.broker === "unavailable") {
      throw new ApiError(503, {
        code: "AGENT_SECRETS_UNAVAILABLE",
        error: "the secrets broker did not answer",
      });
    }
    return body.pending === null ? null : { pending: rows };
  },
  rowsOf: (read) => read?.pending ?? [],
  fallback: (reader) => reader.getCredentialPending(),
};

/** Every credential request waiting on the viewer, as the Inbox's credential-requests section
 *  lists them; `null` is a Dispatch with no secrets broker. The read of the credential requests'
 *  view (`credentialRequestsList`), which the shell holds on every signed-in page
 *  (`useCredentialRequestsView`): each frame lands in it, and nothing reads it again on a timer,
 *  on focus or on an event. A server restarted with a broker configured since answers the view's
 *  resume with its list. */
export const credentialPendingQuery = () => projectedReadQuery(credentialRequestsList);

/** Holds the credential requests' view: the shell, on every signed-in page, so every reader of
 *  `credentialPendingQuery` - the Inbox's section and number, Settings - draws what the broker
 *  holds now. */
export function useCredentialRequestsView(): void {
  useListView(credentialRequestsList);
}

/** Resolves once the credential requests' read holds no request `recordId`: the frame that takes
 *  it out has landed, or no read of the list is kept any more. What a dismissal waits for: the view
 *  reads the broker at once after it, and its frame takes the row away. */
export function untilRequestLeaves(client: QueryClient, recordId: string): Promise<void> {
  const queryKey = credentialPendingQuery().queryKey;
  const hash = hashKey(queryKey);
  const holds = () =>
    client
      .getQueryData<CredentialPendingResponse | null>(queryKey)
      ?.pending?.some((row) => row.record_id === recordId) === true;
  if (!holds()) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.query.queryHash !== hash) return;
    if (event.type !== "removed" && holds()) return;
    stop();
    resolve();
  });
  return promise;
}

/** What the Inbox knows about the credential requests waiting on the viewer. `listed` carries the
 *  list, empty where the broker is not configured (a deployment without one has none); while the
 *  list is `loading`, `requests` is empty and the Inbox claims nothing about them. `failed` means
 *  no list has ever loaded and a read of it has failed (`standsFailed`): the first read failed
 *  with no row to hold - the broker's failure in the view's first answer, or the route read after
 *  a refusal failing - and it keeps reporting that failure while it is read again. A frame that
 *  comes after a list loaded replaces that list, and a failure after it keeps the list's rows, so
 *  a list once `listed` stays `listed`. */
export interface CredentialRequests {
  /** Whether the listed rows are current: false while the read is in error and holds rows of an
   *  earlier answer - after a refusal of the view the rows it held and then the route's, until the
   *  view's next frame; after the broker's failure the view's last - which the section draws marked
   *  as not current (`ListNotCurrent`), and which the shell's Inbox number does not count
   *  (`inboxCountOf`, `features/inbox/useInboxCount.ts`). A list `loading` or `failed` lists no
   *  row, and is true. */
  current: boolean;
  requests: readonly CredentialPendingRow[];
  status: "failed" | "listed" | "loading";
}

/** The one reading of the credential-request list. The section that lists the requests, the
 *  Inbox's empty state and every `Needs you` count read it here, so none of them can count a
 *  request another does not show; and a list still `loading` or `failed` is counted by none of
 *  them, which draw no number until it is `listed`. A `listed` list that is not current is shown
 *  on the Inbox, marked so, and the Inbox's Blocked on you counts it as it is shown; the shell's
 *  Inbox number, which no mark goes with, counts it not at all and draws no number until it is
 *  current again. */
export function useCredentialRequests(): CredentialRequests {
  return credentialRequestsOf(useQuery(credentialPendingQuery()));
}

/** `useCredentialRequests`'s reading of a read of `credentialPendingQuery` a caller already holds,
 *  so a caller that reads more of that read than the list opens no second observer of it. */
export function credentialRequestsOf(
  pending: Pick<
    UseQueryResult<CredentialPendingResponse | null>,
    "data" | "errorUpdateCount" | "isError" | "isPending"
  >
): CredentialRequests {
  if (standsFailed(pending)) return { current: true, requests: [], status: "failed" };
  if (pending.isPending) return { current: true, requests: [], status: "loading" };
  return { current: !pending.isError, requests: pending.data?.pending ?? [], status: "listed" };
}
