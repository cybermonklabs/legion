import { useMutation, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, apiErrorMessage, forceStartRequest } from "../../api/client";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { pageHeaderControl } from "../../theme/classes";
import { FORCE_START, READ_ONLY, whoAmIScopesQueryKey } from "../settings/dispatch-scope-choices";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";

/** Current authority only: a failed refresh can retain an earlier scoped answer. */
export function ForceStartControl({ issueKey }: { issueKey: string }): ReactNode {
  const callerScopes = useQuery({
    queryFn: () => api.whoAmIScopes(),
    queryKey: whoAmIScopesQueryKey,
  });
  if (
    !callerScopes.isSuccess ||
    !callerScopes.data.includes(FORCE_START.id) ||
    callerScopes.data.includes(READ_ONLY.id)
  )
    return null;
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
