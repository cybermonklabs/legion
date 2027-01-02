import { awaitsDecision, signInScopes } from "@legion/contracts/dispatch-api-constants";
import type { CredentialPendingRow } from "@legion/contracts/dispatch-api-v2";
import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef } from "react";
import { Link } from "react-router-dom";
import { api, apiErrorMessage, credentialDismissalRequest } from "../../api/client";
import {
  type CredentialRequests,
  credentialPendingKey,
  credentialPendingQuery,
  credentialWaitingCountQuery,
} from "../../api/credential-pending";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import {
  causedByReader,
  focusableIn,
  focusedOutOfSight,
  focusNoScroll,
  inSightWhole,
  ownStopOf,
  pressLive,
  pressOfWrite,
  useFocusLossOwner,
  type WritePress,
} from "../../components/focus-place";
import { armHeldClick, useReadPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { LabelPill } from "../../components/Pill";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { signInScopesText } from "../../lib/dispatch-scope-choices";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  pressClearanceAround,
} from "../../theme/shell-classes";
import { useAgentStates } from "../refs/agent-registry";
import { doubtedNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { CredentialSessionLines } from "./CredentialSessionLines";
import { brokerPage } from "./logic/brokerPage";
import { useMachineCodePage } from "./logic/capabilities";

const rowLineClass = "flex flex-wrap items-center gap-2 text-sm";
const rowLinkClass = `${rowLineClass} rounded-lg outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

function requestKindLabel(row: CredentialPendingRow): string {
  if (signInScopes(row) !== null) return "Dispatch sign-in";
  return row.kind === "launcher_credential" ? "Machine login" : "Secret request";
}

function requestIdentifiers(row: CredentialPendingRow): string {
  return (row.identifiers ?? []).join(", ");
}

function RequestSummary({ row }: { row: CredentialPendingRow }): ReactNode {
  const asked = signInScopes(row);
  return (
    <>
      <LabelPill>{requestKindLabel(row)}</LabelPill>
      <span>{requestIdentifiers(row)}</span>
      {asked === null ? null : <span>asks for {signInScopesText(asked)}</span>}
      <Timestamp at={row.requested_at} className={textMutedOnCanvas} />
    </>
  );
}

function RequestReasonLine({ reason }: { reason: string }): ReactNode {
  return (
    <span className={`${textMutedOnCanvas} whitespace-pre-wrap [overflow-wrap:anywhere]`}>
      {reason === "" ? "It gives no reason." : reason}
    </span>
  );
}

function PendingRowLine({ row }: { row: CredentialPendingRow }): ReactNode {
  const machineCodePage = useMachineCodePage();
  const summary = <RequestSummary row={row} />;
  if (row.kind === "launcher_credential") {
    if (!machineCodePage) {
      return <span className="flex flex-wrap items-center gap-2 text-sm">{summary}</span>;
    }
    return (
      <Link className={rowLinkClass} to="/credentials/machine">
        {summary}
      </Link>
    );
  }
  const page = brokerPage(row.approve_url);
  if (page === null) {
    return <div className={rowLineClass}>{summary}</div>;
  }
  return (
    <a className={rowLinkClass} href={page} rel="noopener noreferrer" target="_blank">
      {summary}
      <span className="sr-only">(opens in a new tab)</span>
    </a>
  );
}

const CREDENTIAL_REQUESTS_NOT_LOADED = "Couldn't load credential requests.";

function ExpiredRowLines({ row }: { row: CredentialPendingRow }): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [unsettledOf, holdThrough] = useListReadBound(credentialPendingQuery().queryKey);
  const unsettled = unsettledOf(row.record_id);
  const request =
    `expired ${requestKindLabel(row).toLowerCase()} ${requestIdentifiers(row)}`.trimEnd();
  const label = `Dismiss ${request}`;
  const dismiss = useKeyedWrite({
    inline: true,
    label: (press: { readonly label: string; readonly recordId: string }) => press.label,
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: credentialPendingKey });
    },
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: (_result, { recordId }, press: WritePress) => {
      void queryClient.invalidateQueries({ queryKey: credentialWaitingCountQuery().queryKey });
      return holdThrough(
        recordId,
        invalidateWaitingForPaused(queryClient, credentialPendingQuery().queryKey),
        press
      );
    },
    request: ({ recordId }) => credentialDismissalRequest(recordId),
    target: () => undefined,
    write: ({ recordId }, bounds) => api.dismissCredentialRequest(recordId, bounds),
  });

  return (
    <>
      <div className={`${rowLineClass} ${pressClearanceAround}`}>
        <RequestSummary row={row} />
        <LabelPill selected>Expired</LabelPill>
        <Button
          aria-label={dismiss.isPending ? `Dismissing ${request}…` : label}
          onClick={(event) => {
            armHeldClick(event);
            submitGuard.guard(() => dismiss.mutate({ label, recordId: row.record_id }));
          }}
          pending={dismiss.isPending}
          variant="secondary-compact"
        >
          {dismiss.isPending ? "Dismissing…" : "Dismiss"}
        </Button>
      </div>
      <p className={`mt-1 text-xs ${textMutedOnCanvas}`}>
        {row.expires_at === undefined ? (
          "Its deadline passed"
        ) : (
          <>
            Its deadline passed <Timestamp at={row.expires_at} />
          </>
        )}
      </p>
      {dismiss.isError ? (
        <p className={`mt-1 text-xs ${dangerText}`}>
          {doubtedNote(
            dismiss.error,
            "the dismissal of this request",
            "made",
            "Pressing Dismiss again sends a new dismissal."
          ) ?? apiErrorMessage(dismiss.error, "Could not dismiss this request.")}
        </p>
      ) : null}
      {!dismiss.isError && unsettled !== undefined ? (
        <p className={dangerText}>
          {CREDENTIAL_REQUESTS_NOT_LOADED} {unsettled}.
        </p>
      ) : null}
    </>
  );
}

export function CredentialRequestsSection({
  credentials: { next, requests, status },
  elementTiming,
}: {
  credentials: CredentialRequests;
  elementTiming?: string | undefined;
}): ReactNode {
  const { agents, isError, isPending, refilling } = useAgentStates({
    sessions: requests.flatMap((row) => [row.session?.enrollment, row.session?.request]),
  });
  const section = useRef<HTMLElement>(null);
  const heldBeforeRead = useRef<ReadonlySet<string | null>>(new Set());
  const morePressed = useRef<WritePress>(null);
  const more = useReadPress(next?.reading === true, () => {
    morePressed.current = pressOfWrite();
    return next?.read();
  });
  const hasMore = next !== undefined;
  useLayoutEffect(() => {
    if (hasMore) heldBeforeRead.current = new Set(requests.map((row) => row.record_id));
  }, [hasMore, requests]);
  const firstNewStop = () => {
    const rows = [...(section.current?.querySelectorAll("[data-credential-request]") ?? [])];
    const held = rows.filter((row) =>
      heldBeforeRead.current.has(row.getAttribute("data-credential-request"))
    );
    const clips = new Map<Element, boolean>();
    return [...rows.filter((row) => !held.includes(row)), ...held.slice(-1)]
      .map((row) => focusableIn(row)[0])
      .find((stop) => stop !== undefined && inSightWhole(stop, clips));
  };
  useFocusLossOwner(section, () => {
    if (!pressLive(morePressed.current) || focusedOutOfSight()) return false;
    const stop = firstNewStop();
    return stop !== undefined && focusNoScroll(stop);
  });
  const moreLeft = useFocusHandOff((control) =>
    section.current === null || causedByReader(control)
      ? undefined
      : (firstNewStop() ?? ownStopOf(section.current))
  );
  if (status === "failed") {
    return <p className={dangerText}>{CREDENTIAL_REQUESTS_NOT_LOADED}</p>;
  }
  if (requests.length === 0 && next === undefined) {
    return null;
  }

  return (
    <section aria-labelledby="credential-requests-heading" className="mb-6" ref={section}>
      <h2
        className={`text-sm font-semibold ${textMutedOnCanvas}`}
        id="credential-requests-heading"
        key={elementTiming}
        {...{ elementtiming: elementTiming }}
      >
        Credential requests
      </h2>
      <ul className="mt-2 space-y-2">
        {requests.map((row) => {
          const isSignIn = signInScopes(row) !== null;
          return (
            <li data-credential-request={row.record_id} key={row.record_id}>
              {awaitsDecision(row) ? <PendingRowLine row={row} /> : <ExpiredRowLines row={row} />}
              <div className="mt-1 flex flex-col gap-1 text-xs">
                {!isSignIn && (
                  <CredentialSessionLines
                    agents={agents}
                    isError={isError}
                    isPending={isPending}
                    refilling={refilling}
                    session={row.session}
                  />
                )}
                {(row.kind === "agent_secret" || isSignIn) && (
                  <RequestReasonLine reason={row.reason} />
                )}
              </div>
            </li>
          );
        })}
      </ul>
      {next === undefined ? null : (
        <div className="mt-2 flex flex-wrap items-center gap-3">
          {next.failed ? (
            <p className={`text-sm ${dangerText}`} role="alert">
              Couldn't load more credential requests.
            </p>
          ) : null}
          <Button
            onClick={more.onClick}
            pending={next.reading}
            ref={moreLeft}
            type="button"
            variant="ghost"
          >
            {next.failed ? "Retry" : "Show more credential requests"}
          </Button>
        </div>
      )}
    </section>
  );
}
