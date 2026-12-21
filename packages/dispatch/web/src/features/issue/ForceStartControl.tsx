import type { ForceStartResponse } from "@legion/contracts/dispatch-api-v2";
import { skipToken, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api, apiErrorMessage, forceStartRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { heldPress } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { pageHeaderControl } from "../../theme/classes";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { badgeReachHandlers } from "./badge-select";

/** Marks the Force start trigger, so a view that restores focus to it finds it by this mark and
 *  not by its accessible name, which is copy. */
const FORCE_START_TRIGGER_ATTRIBUTE = "data-force-start-trigger";
export const FORCE_START_TRIGGER_SELECTOR = `[${FORCE_START_TRIGGER_ATTRIBUTE}]`;

/** Observe AuthGate's cookie-authority answer without starting another read.
 *  A failed refresh can retain cached authority, so only a successful answer grants visibility. */
export function ForceStartControl({ issueKey }: { issueKey: string }): ReactNode {
  const signedIn = useQuery({ ...whoAmIQuery(), enabled: false });
  if (!signedIn.isSuccess || signedIn.data.force_start !== true) return null;
  const { login } = signedIn.data;
  return <ForceStartAction issueKey={issueKey} key={`${login}:${issueKey}`} login={login} />;
}

type PendingStart = Extract<ForceStartResponse, { state: "pending" }>;
type OpenStart =
  | { readonly action: "requesting"; readonly outcome?: undefined }
  | { readonly action?: "checking"; readonly outcome: PendingStart };
type OpenStarts = ReadonlyMap<string, OpenStart>;

function ForceStartAction({ issueKey, login }: { issueKey: string; login: string }): ReactNode {
  const client = useQueryClient();
  const openKey = ["force-start-open", login] as const;
  const resultKey = ["force-start-result", login, issueKey] as const;
  // A List row can be offscreen longer than the lifetime of its inactive query.
  const { data: open } = useQuery({
    queryKey: openKey,
    queryFn: skipToken,
    gcTime: Infinity,
    select: (starts: OpenStarts) => starts.get(issueKey),
  });
  const { data: settled } = useQuery<ForceStartResponse | null>({
    queryKey: resultKey,
    queryFn: skipToken,
  });
  const outcome = open?.outcome ?? settled;
  const setOpen = (state?: OpenStart) => {
    client.setQueryData<OpenStarts>(openKey, (current) => {
      if (state === undefined && !current?.has(issueKey)) return current;
      const next = new Map(current);
      if (state === undefined) next.delete(issueKey);
      else next.set(issueKey, state);
      return next;
    });
  };
  const press = useSubmitGuard();
  const create = useKeyedWrite({
    inline: true,
    label: () => `Force start ${issueKey}`,
    onMutate: () => {
      client.setQueryData<ForceStartResponse | null>(resultKey, null);
      setOpen({ action: "requesting" });
    },
    onSettled: (answer) => {
      if (answer?.state === "pending") {
        setOpen({ outcome: answer });
      } else {
        client.setQueryData<ForceStartResponse | null>(resultKey, answer ?? null);
        setOpen();
      }
    },
    request: () => forceStartRequest(issueKey),
    target: () => `force-start:${issueKey}`,
  });
  const recovery = useMutation({
    mutationFn: (request: string) => api.forceStartRequestState(issueKey, request),
    networkMode: "always",
    onMutate: () => {
      if (open?.outcome !== undefined) setOpen({ action: "checking", outcome: open.outcome });
    },
    onSettled: (data) => {
      if (data?.result != null) {
        client.setQueryData<ForceStartResponse | null>(resultKey, data.result);
        setOpen();
      } else if (open?.outcome !== undefined) {
        setOpen({ outcome: open.outcome });
      }
    },
  });
  const busy = open?.action !== undefined || create.isPending || recovery.isPending;
  const start = () => {
    if (busy) return;
    press.guard(() => {
      recovery.reset();
      create.mutate(undefined, { onSettled: () => press.release() });
    });
  };
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2" {...badgeReachHandlers()}>
      <button
        aria-label={`Force start ${issueKey}`}
        {...{ [FORCE_START_TRIGGER_ATTRIBUTE]: "" }}
        className={pageHeaderControl}
        {...heldPress(busy || outcome?.state === "started" || outcome?.state === "pending", start)}
        type="button"
      >
        {open?.action === "requesting" ? "Requesting start…" : "Force start"}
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
          {open?.action === "checking" ? "Checking…" : "Check result"}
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
