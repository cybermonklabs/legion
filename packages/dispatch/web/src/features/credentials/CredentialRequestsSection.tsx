import { awaitsDecision, signInScopes } from "@legion/contracts/dispatch-api-constants";
import { Button, Row, RowActions, RowGrid, RowMetadata, RowState, RowWords } from "@legion/design";
import { pressOfWrite, type WritePress } from "@legion/design/components/focus-place";
import { LabelPill } from "@legion/design/components/Pill";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
} from "@legion/design/theme/shell-classes";
import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { api, apiErrorMessage } from "../../api/client";
import { invalidateWaitingForPaused } from "../../api/query-client";
import { useListReadBound } from "../../api/read-bound";
import type { CredentialPendingRow } from "../../api/types";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { useAgents } from "../conversation/useAgents";
import { Timestamp } from "../refs/Timestamp";
import { signInScopesText } from "../settings/dispatch-scope-choices";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { CredentialSessionLines } from "./CredentialSessionLines";
import { brokerPage } from "./logic/brokerPage";
import { useMachineCodePage } from "./logic/capabilities";
import { credentialSessionNamesAnyone } from "./logic/session";
import { type CredentialRequests, credentialPendingQuery } from "./pending";

const rowLineClass = "flex w-full flex-wrap items-center gap-2 type-body";
const rowLinkClass = `${rowLineClass} rounded-control outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** What a request's kind is called on its line. A machine login's record whose `dispatch_scopes`
 *  is a list is a Dispatch sign-in, decided on the same page but holding no session or secret. */
function requestKindLabel(row: CredentialPendingRow): string {
  if (signInScopes(row) !== null) return "Dispatch sign-in";
  return row.kind === "launcher_credential" ? "Machine login" : "Secret request";
}

/** What a request names, as its line lists it. */
function requestIdentifiers(row: CredentialPendingRow): string {
  return (row.identifiers ?? []).join(", ");
}

/** What every request's first line shows, pending or expired: its kind, what it names, and when
 *  it was asked. A Dispatch sign-in's line also names the scopes it asks for, in the words Settings
 *  uses for them, a word this build does not know as itself, and "no scope" where it asks for
 *  none. */
function RequestSummary({ row }: { row: CredentialPendingRow }): ReactNode {
  const asked = signInScopes(row);
  return (
    <Row className="min-w-0 flex-1" data-credential-summary="">
      <RowGrid>
        <RowMetadata className="type-body">
          <LabelPill>{requestKindLabel(row)}</LabelPill>
          <Timestamp at={row.requested_at} className={textMutedOnCanvas} ownStop />
        </RowMetadata>
        <RowWords>
          <div className="flex flex-wrap items-center gap-2 type-body">
            <span>{requestIdentifiers(row)}</span>
            {asked === null ? null : <span>asks for {signInScopesText(asked)}</span>}
          </div>
        </RowWords>
      </RowGrid>
    </Row>
  );
}

/** What a Dispatch sign-in's row says under its line in place of a session: a sign-in names no
 *  session, so the reason its request gave, verbatim, is what tells one session or tool's sign-in
 *  from another's; a sign-in that gave none says so. */
function SignInReasonLine({ reason }: { reason: string }): ReactNode {
  return (
    <span className={`${textMutedOnCanvas} whitespace-pre-wrap [overflow-wrap:anywhere]`}>
      {/* The reason the request gave, as it typed it: the reading list's
          `credential-request-reason`. */}
      {reason === "" ? "It gives no reason." : reason}
    </span>
  );
}

/** One pending request's line. A machine (`launcher_credential`) record is decided only through
 *  the code-lookup route, so its line links to the code-entry page rather than trying to deep-link
 *  the specific pending request — and only while this deployment serves that page, which it does
 *  only while the broker serves the device grant (`useMachineCodePage`); with no such page the
 *  line is plain text, since there is nowhere to send the person. A secret request is decided on
 *  the secrets broker's own page, so its line is a plain link there, leaving Dispatch in the same
 *  tab; from a broker that names no page (one older than it), the line is the same summary with
 *  no link at all, since Dispatch decides no secret request of its own any more. */
function PendingRowLine({ row }: { row: CredentialPendingRow }): ReactNode {
  const machineCodePage = useMachineCodePage();
  const summary = <RequestSummary row={row} />;
  if (row.kind === "launcher_credential") {
    if (!machineCodePage) {
      return (
        <Row data-credential-pending="">
          <div className={rowLineClass}>{summary}</div>
        </Row>
      );
    }
    return (
      <Row data-credential-pending="">
        <Link className={rowLinkClass} to="/credentials/machine">
          {summary}
        </Link>
      </Row>
    );
  }
  const page = brokerPage(row.approve_url);
  if (page === null) {
    return (
      <Row data-credential-pending="">
        <div className={rowLineClass}>{summary}</div>
      </Row>
    );
  }
  return (
    <Row data-credential-pending="">
      <a className={rowLinkClass} href={page}>
        {summary}
      </a>
    </Row>
  );
}

/** What the section says when its list failed to load, and what an expired row says before why
 *  the list read after its dismissal has not settled. */
const CREDENTIAL_REQUESTS_NOT_LOADED = "Couldn't load credential requests.";

/** One expired request's lines: the summary a pending row shows, marked "Expired", with a Dismiss
 *  button, and when its deadline passed (the line says only that it passed when the broker names
 *  no deadline). Nobody decided it before that deadline, and every decision of it is refused now,
 *  so it links nowhere - not to the broker's page, not to the machine-code page - and dismissing
 *  it is all that is left: the dismissal takes it out of every list for good, a shared request's
 *  included. Each row makes its own dismissal and shows its own refusal under it (the broker's
 *  message: `NOT_APPROVER`, `RECORD_PENDING`, `RECORD_TERMINAL`, `NOT_FOUND`), as
 *  `RevocableList` does for a revoke; a dismissal that lands and one refused both read the list
 *  again, since either answer says what the broker now holds. Dismiss is held (`heldPress`), not
 *  disabled, while its write is out and through the read that takes the row away, so it keeps the
 *  focus until the row goes; the submit guard drops a second press that lands before the hold is
 *  drawn. Every expired row's dismissal reads the one list again, so every row takes that list's
 *  one hold (`useListReadBound`): a later dismissal forgets why an earlier one's read had not
 *  settled, whichever row's it was, and a row says why that read has not settled only where its
 *  own dismissal made the latest one. */
function ExpiredRowLines({ row }: { row: CredentialPendingRow }): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const [unsettledOf, holdThrough] = useListReadBound(credentialPendingQuery().queryKey);
  const unsettled = unsettledOf(row.record_id);
  const label =
    `Dismiss expired ${requestKindLabel(row).toLowerCase()} ${requestIdentifiers(row)}`.trimEnd();
  // The row shows a refused dismissal itself, under its own line. The press carries the request
  // it dismisses and the name it shows by, so a Retry and the words it ends with are of that
  // request whatever this row is drawn for by then.
  const dismiss = useKeyedWrite({
    inline: true,
    label: (press: { readonly label: string; readonly recordId: string }) => press.label,
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: credentialPendingQuery().queryKey });
    },
    onSettled: () => submitGuard.release(),
    // Pending, and Dismiss held, through the read of the list that takes the row away. That read
    // settles either way, and a failed one lets the button go. A read that has not settled by the
    // request deadline (`REQUEST_DEADLINE_MS`) - one paused while the browser is offline - lets
    // it go then, and the row says why the list is not read yet (`useListReadBound`), until it
    // settles or another row's dismissal makes the next one.
    // The read waits on a fetch the network had already paused, which that deadline ends too
    // (`invalidateWaitingForPaused`). The hold is the press's the dismissal began under
    // (`pressOfWrite`).
    onMutate: pressOfWrite,
    onSuccess: (_result, { recordId }, press: WritePress) =>
      holdThrough(
        recordId,
        invalidateWaitingForPaused(queryClient, credentialPendingQuery().queryKey),
        press
      ),
    method: "POST",
    write: ({ recordId }, bounds) => api.dismissCredentialRequest(recordId, bounds),
  });

  const asked = signInScopes(row);
  return (
    <Row data-credential-expired="">
      <RowGrid>
        <RowMetadata className="type-body">
          <LabelPill>{requestKindLabel(row)}</LabelPill>
          <Timestamp at={row.requested_at} className={textMutedOnCanvas} ownStop />
        </RowMetadata>
        <RowWords>
          <div className="flex flex-wrap items-center gap-2 type-body">
            <span>{requestIdentifiers(row)}</span>
            {asked === null ? null : <span>asks for {signInScopesText(asked)}</span>}
          </div>
        </RowWords>
        <RowState>
          <LabelPill selected>Expired</LabelPill>
        </RowState>
        <RowActions>
          <Button
            aria-label={label}
            className="type-meta font-normal"
            held={dismiss.isPending}
            onPress={() =>
              submitGuard.guard(() => dismiss.mutate({ label, recordId: row.record_id }))
            }
            variant="secondary"
          >
            Dismiss
          </Button>
        </RowActions>
      </RowGrid>
      <p className={`mt-1 type-meta ${textMutedOnCanvas}`}>
        {row.expires_at === undefined ? (
          "Its deadline passed"
        ) : (
          <>
            Its deadline passed <Timestamp at={row.expires_at} ownStop />
          </>
        )}
      </p>
      {/* A dismissal the reader stopped may have been made, and Dismiss is a press of its own,
          under a key of its own: it never makes the stopped dismissal again. */}
      {dismiss.isError ? (
        <p className={`mt-1 type-meta ${dangerText}`}>
          {dismiss.error instanceof SendStoppedError
            ? stoppedWriteNote("the dismissal of this request", "made", {
                anew: "Pressing Dismiss again sends a new dismissal.",
              })
            : apiErrorMessage(dismiss.error, "Could not dismiss this request.")}
        </p>
      ) : null}
      {/* A list read that has not settled is said as the section says a list that failed to
          load, in the same line. */}
      {!dismiss.isError && unsettled !== undefined ? (
        <p className={dangerText}>
          {CREDENTIAL_REQUESTS_NOT_LOADED} {unsettled}.
        </p>
      ) : null}
    </Row>
  );
}

/** The Inbox's supplementary credential-requests section, mounted above the ask sections, from the
 *  Inbox's own reading of the list (`useCredentialRequests`), which its Blocked on you control and
 *  its empty state read too. A pending request's line leads to where it is decided; an expired
 *  one's is marked, links nowhere and offers Dismiss (`ExpiredRowLines`), and the broker lists
 *  every pending row before the expired ones. A Dispatch with no secrets broker lists none, so the
 *  whole section hides silently - the one deliberate quiet path; a failure is surfaced only when no
 *  list has ever loaded (a later poll failing keeps showing the last list it held,
 *  `useCredentialRequests`'s `status` stays `listed`). Calls `useAgents` once for every row in
 *  the list (before either early return, so the hook always runs), rather than once per
 *  `CredentialSessionLines` instance, for every row's directory and machine; the shell's one
 *  poller (`AgentRegistryPoller`) refreshes that list, so N listed rows never phase N polls of
 *  their own (LEGION-587's review, round 3). A Dispatch sign-in names no session, so its row shows
 *  its reason where another shows its session (`SignInReasonLine`). */
export function CredentialRequestsSection({
  credentials: { requests, status },
  elementTiming,
}: {
  credentials: CredentialRequests;
  elementTiming?: string | undefined;
}): ReactNode {
  const { agents, isError, isPending, refilling } = useAgents(
    requests.some((row) => credentialSessionNamesAnyone(row.session)),
    true
  );
  // Inbox supplies the heading's target only when this section is its sole settled content.
  // `emptyStateMessage` decides whether the list draws an empty state instead.
  // A failure line is never a first-screen target.
  // The heading's key gives Chromium a fresh text paint when that target becomes eligible.
  if (status === "failed") {
    return <p className={dangerText}>{CREDENTIAL_REQUESTS_NOT_LOADED}</p>;
  }
  if (requests.length === 0) {
    return null;
  }

  return (
    <section aria-labelledby="credential-requests-heading" className="mb-6">
      <h2
        className={`type-body font-semibold ${textMutedOnCanvas}`}
        id="credential-requests-heading"
        key={elementTiming}
        {...{ elementtiming: elementTiming }}
      >
        Credential requests
      </h2>
      <ul className="mt-2 space-y-2">
        {requests.map((row) => (
          <li key={row.record_id}>
            {awaitsDecision(row) ? <PendingRowLine row={row} /> : <ExpiredRowLines row={row} />}
            <div className="mt-1 flex flex-col gap-1 type-meta">
              {signInScopes(row) === null ? (
                <CredentialSessionLines
                  agents={agents}
                  isError={isError}
                  isPending={isPending}
                  refilling={refilling}
                  session={row.session}
                />
              ) : (
                <SignInReasonLine reason={row.reason} />
              )}
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}
