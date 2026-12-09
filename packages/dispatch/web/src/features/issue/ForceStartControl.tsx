import { useMutation, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, apiErrorMessage, forceStartRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { pageHeaderControl } from "../../theme/classes";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";

/** Whether the signed-in answer grants Force start: AuthGate's cookie-authority answer, observed
 *  without starting another read. A failed refresh can retain cached authority, so only a
 *  successful answer grants it. The control reads it, and so does a table that keeps room for the
 *  control only where it can show (the Issues list, `IssuesTable`). */
export function useForceStartGranted(): boolean {
  const signedIn = useQuery({ ...whoAmIQuery(), enabled: false });
  return signedIn.isSuccess && signedIn.data.force_start === true;
}

export function ForceStartControl({ issueKey }: { issueKey: string }): ReactNode {
  const granted = useForceStartGranted();
  if (!granted) return null;
  return <ForceStartAction issueKey={issueKey} key={issueKey} />;
}

function ForceStartAction({ issueKey }: { issueKey: string }): ReactNode {
  const press = useSubmitGuard();
  const create = useKeyedWrite({
    inline: true,
    label: () => `Force start ${issueKey}`,
    request: () => forceStartRequest(issueKey),
    target: () => `force-start:${issueKey}`,
  });
  const recovery = useMutation({
    mutationFn: (request: string) => api.forceStartRequestState(issueKey, request),
    networkMode: "always",
  });
  const outcome = recovery.data?.result ?? create.data;
  const busy = create.isPending || recovery.isPending;
  const start = () => {
    if (busy) return;
    press.guard(() => {
      recovery.reset();
      create.mutate(undefined, { onSettled: () => press.release() });
    });
  };
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <button
        aria-label={`Force start ${issueKey}`}
        className={pageHeaderControl}
        {...heldPress(busy || outcome?.state === "started" || outcome?.state === "pending", start)}
        type="button"
      >
        {create.isPending ? "Requesting start…" : "Force start"}
      </button>
      {outcome == null ? null : (
        <span className="break-words text-sm" role="status">
          {outcome.state === "started" ? "Started." : null}
          {outcome.state === "refused" ? `Refused: ${outcome.code}: ${outcome.message}` : null}
          {outcome.state === "pending" ? "Pending. No outcome is known." : null}
          {` Request: ${outcome.request_id}`}
        </span>
      )}
      {outcome?.state === "pending" ? (
        <button
          className={pageHeaderControl}
          {...heldPress(busy, () => recovery.mutate(outcome.request_id))}
          type="button"
        >
          {recovery.isPending ? "Checking…" : "Check result"}
        </button>
      ) : null}
      {create.isError ? (
        <QueryError
          error={create.error}
          message={
            endedWithoutVerdict(create.error)
              ? "Force start is unsettled. No outcome is known."
              : apiErrorMessage(create.error, "Could not request Force start.")
          }
          onRetry={create.retry}
          retrying={busy}
        />
      ) : null}
      {create.unanswered === undefined ? null : (
        <span role="status">Force start was requested, but its outcome is unknown.</span>
      )}
      {recovery.isError ? (
        <QueryError
          error={recovery.error}
          message={apiErrorMessage(recovery.error, "Could not read the Force start result.")}
          onRetry={() => outcome && recovery.mutate(outcome.request_id)}
          retrying={busy}
        />
      ) : null}
    </div>
  );
}
