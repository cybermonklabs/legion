import { hashKey, type QueryClient, useQueries, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";

import { ApiError, answerAskRequest, isSpecFormRefusal } from "../../api/client";
import type { Artifact, Ask, AskApproval, AskApprovalDocument, InboxRow } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { approvalPillClassName } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { primaryButtonDisabled, successText, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import {
  approvalDocuments,
  approvalRefusalRead,
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  setFormRefusal,
  settlePress,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { reviewReadKeys } from "../doc/review-reads";
import { WRAPPING_NAME_CLASS } from "../refs/byline-classes";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { LateStatus } from "../writes/LateStatus";
import { keptNote, stoppedNote } from "../writes/useKeyedWrite";
import { stillSendingText } from "../writes/write-words";
import { answerAskInput } from "./answer-ask";
import type { AskPress } from "./ask-writes";
import { startPressRead } from "./inbox-row-reads";
import { AskAnswerWritesContext, useOutstandingAnswerWrite } from "./outstanding-answers";
import { ownerReadKeys } from "./owner-reads";
import { artifactQueryOptions } from "./PaneDocument";
import { formRefusalVersionsOf } from "./useAskAnswerForm";

/** The words of the request's documents and of its Approve. */
const APPROVAL_REQUEST_WORDS = Object.freeze({
  approve: "Approve",
  approved: "Approved",
  approving: "Approving…",
  awaiting: "Awaiting approval",
  /** After a count in the phone item: "2 await you". */
  await_you: "await you",
  /** After one document's name and version in the phone item, read out and in its title:
   *  "Verification v2 awaits you". */
  awaits_you: "awaits you",
  documents: "Documents of this request",
  /** Dispatch's `ASK_EDITED`: a document of the request has a version the reader was not shown. */
  edited:
    "Nothing was approved: a document of this request changed after it was drawn here. Read the versions it names now, then approve again.",
  failed: "Could not send your approval.",
  /** Past `SEND_DEADLINE_MS` while still being tried under its key (`stillSendingText`). */
  late: stillSendingText("approval", "recorded"),
  made: "recorded",
  what: "your approval",
} as const);

/** One requested document and its approval state at the named version. */
interface RequestDocument {
  readonly document: AskApprovalDocument;
  readonly state: "pending" | "failed" | "approved" | "awaiting";
}

/**
 * Each requested document's approval state and read failure. Reads use the document page's
 * own key (`artifactQueryOptions`), which the column's lead document shares. `enabled` holds
 * these reads until the column has read the lead document. A cached success already supplies
 * the controls during a background refresh; a failed branch is terminal only after retries end.
 *
 * A request's first document alone does not say whether the request still waits on the reader:
 * a request of a spec and its Verification document, whose spec was approved before the request
 * or carried since, leaves the spec approved while the Verification document waits.
 */
export function useRequestDocuments(
  approval: AskApproval | undefined,
  enabled: boolean
): { readonly documents: readonly RequestDocument[]; readonly terminal: boolean } {
  const documents = approvalDocuments(approval);
  const reads = useQueries({
    queries: documents.map((document) => ({
      ...artifactQueryOptions(document.artifact_id),
      enabled,
    })),
  });
  return {
    documents: documents.map((document, index): RequestDocument => {
      const read = reads[index];
      if (read?.isError) return { document, state: "failed" };
      if (read?.data === undefined) return { document, state: "pending" };
      const approval = read.data.approval;
      return {
        document,
        state:
          approval?.state === "approved" && approval.version === document.version
            ? "approved"
            : "awaiting",
      };
    }),
    terminal: reads.every(
      (read) => !read.isPending && (!read.isError || read.fetchStatus === "idle")
    ),
  };
}

/** Sends, at the press that opens the request, the read of its lead document that the column
 *  draws it from and each read of `useRequestDocuments`, under the same keys, so its controls draw
 *  once they answer rather than once the column settles. */
export function startRequestDocumentReads(
  client: QueryClient,
  approval: AskApproval | undefined
): void {
  if (approval === undefined) return;
  const ids = new Set([
    approval.artifact_id,
    ...approvalDocuments(approval).map(({ artifact_id }) => artifact_id),
  ]);
  for (const id of ids) startPressRead(client, artifactQueryOptions(id));
}

/** Draw Approve for a known waiting document or a failed read. The server decides the answer. */
function awaitsReview(documents: readonly RequestDocument[]): boolean {
  return documents.some(({ state }) => state === "awaiting" || state === "failed");
}

/** Whether each document was read and stands approved at the requested version. */
export function requestDocumentsApproved(documents: readonly RequestDocument[]): boolean {
  return documents.length > 0 && documents.every(({ state }) => state === "approved");
}

/** A document's name as the phone item says it: without its extension, its first letter
 *  capital, so "verification.md" reads "Verification". It does not use the new page's
 *  `sentenceCase`: `page-words.ts` belongs to the new page, and no chunk of today's pages may
 *  hold it (`web/scripts/today-chunks.ts`, rule 1). */
function documentWord(name: string): string {
  const bare = name.replace(/\.[a-z0-9]+$/i, "");
  return `${bare.charAt(0).toUpperCase()}${bare.slice(1)}`;
}

/** The phone item shows the full name and version of one document known to wait, or a count
 *  if several wait. The label wraps, and pending and failed reads contribute nothing.
 *  For one document, the title and screen reader text add "awaits you" after the version.
 *  Inside an Inbox result the pill is the request's timed state, built again for each
 *  generation and each label. */
export function RequestAwaits({ documents }: { documents: readonly RequestDocument[] }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  let firstWaiting: AskApprovalDocument | undefined;
  let waitingCount = 0;
  for (const { document, state } of documents) {
    if (state !== "awaiting") continue;
    firstWaiting ??= document;
    waitingCount++;
  }
  if (firstWaiting === undefined) return null;
  const only = waitingCount === 1;
  const label = only
    ? `${documentWord(firstWaiting.name)} v${firstWaiting.version}`
    : `${waitingCount} ${APPROVAL_REQUEST_WORDS.await_you}`;
  const attributes = {
    "data-request-awaits": "",
    title: only ? `${label} ${APPROVAL_REQUEST_WORDS.awaits_you}` : label,
  };
  const className = approvalPillClassName("awaiting", "compact");
  const words = (
    <>
      {label}
      {only ? <span className="sr-only">{` ${APPROVAL_REQUEST_WORDS.awaits_you}`}</span> : null}
    </>
  );
  return identifier === undefined ? (
    <span className={className} {...attributes}>
      {words}
    </span>
  ) : (
    <InboxOpenTextBox
      attributes={attributes}
      className={className}
      identifier={identifier}
      shows={[attributes.title]}
    >
      {words}
    </InboxOpenTextBox>
  );
}

/** One document of the request, with its version and, once read, its state. Inside an Inbox
 *  result the state's words are a box of their own that wraps with the line
 *  (`WRAPPING_NAME_CLASS`), built again for each generation and each state, so a state read
 *  after the rest of the result painted times its own paint. */
function RequestDocumentItem({ document, state }: RequestDocument): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const words =
    state === "pending" || state === "failed" ? null : ` · ${APPROVAL_REQUEST_WORDS[state]}`;
  const tone = state === "approved" ? successText : textMutedOnCanvas;
  return (
    <li data-request-document={document.artifact_id}>
      <span className={`font-medium ${textSecondaryOnCanvas}`}>{document.name}</span>{" "}
      <span className={textMutedOnCanvas}>v{document.version}</span>
      {words === null ? null : identifier === undefined ? (
        <span className={tone}>{words}</span>
      ) : (
        <InboxOpenTextBox
          className={`${WRAPPING_NAME_CLASS} ${tone}`}
          identifier={identifier}
          shows={[words]}
        >
          {words}
        </InboxOpenTextBox>
      )}
    </li>
  );
}

/** The press of Approve: the request at the revision the column drew, the surface and document
 *  versions the form refusal answers, and the document names for the pending-writes indicator. */
interface ApprovePress extends AskPress {
  readonly at: FormRefusalPress;
  readonly names: string;
}

/** What the column says of Dispatch's refusal of an Approve, or of an error. */
function approvalFailureMessage(error: Error): string {
  if (error instanceof ApiError) {
    return error.code === "ASK_EDITED" ? APPROVAL_REQUEST_WORDS.edited : error.message;
  }
  return APPROVAL_REQUEST_WORDS.failed;
}

/** The subject an Approve of the request `askId` is of (`WriteSpec.subject`), which the column
 *  drawn for that request takes a kept one up by. */
function approvalSubject(askId: string): string {
  return `approval:${askId}`;
}

/** Reads again each document of the request `approval`, once Dispatch refused an Approve of it
 *  `ASK_EDITED`: a document has a version the column did not draw. */
function invalidateRequestDocuments(
  queryClient: QueryClient,
  approval: AskApproval | undefined
): void {
  for (const { artifact_id } of approvalDocuments(approval)) {
    void queryClient.invalidateQueries({ queryKey: ["artifact", artifact_id] });
  }
}

/** Refresh the ask owner's reads and each reviewed document's reads once per key.
 *  Use the lead document's owner for any document that is not cached. */
function invalidateRequestReviewReads(queryClient: QueryClient, ask: Ask, lead: Artifact): void {
  const keys = ownerReadKeys(ask);
  for (const { artifact_id: id } of approvalDocuments(ask.approval)) {
    const document =
      queryClient.getQueryData<Artifact>(["artifact", id]) ??
      (id === lead.id ? lead : { id, issue_key: lead.issue_key, project: lead.project });
    keys.push(...reviewReadKeys(document));
  }

  const seen = new Set<string>();
  for (const queryKey of keys) {
    const key = hashKey(queryKey);
    if (seen.has(key)) continue;
    seen.add(key);
    void queryClient.invalidateQueries({ queryKey });
  }
}

/**
 * An approval request in the Inbox's reading column:
 * each document it covers, with the version the request names and its own state, and Approve
 * while any of them waits on the reader's review.
 *
 * Approve answers the request as Dashboard's card answers it, `POST /api/v1/asks/{id}/answer`
 * with `expected_edited_at` at the revision of the request the column drew (`answerAskInput`).
 * Dispatch then reviews every document the request names, each at the version it names, in one
 * write, under its own rules of who may approve. A new version of any of them moves the request
 * and its revision, so an answer to the revision drawn is refused `ASK_EDITED` and stores no
 * review: the column says so, reads the Inbox again, and offers the request at its new versions.
 * Any other refusal is shown in Dispatch's own words, and nothing more is written.
 *
 * A form refusal (`SPEC_FORM`) is kept for the request and the versions judged. If the lead
 * document's header chip reads that key at those versions, it shows the refusal and opens
 * Request changes with Dispatch's reason. Otherwise the request's own alert shows the refusal.
 *
 * The answer is the reader's own, as a card's is (`useOutstandingAnswerWrite`, the Inbox's answer
 * writes): the row leaves the Inbox as it goes and comes back if Dispatch refuses it, and the
 * Inbox holds the ask under the column while the answer is out or refused, so the column shows
 * the refusal.
 *
 * Past `SEND_DEADLINE_MS` the column says Dispatch has not confirmed the approval yet with Stop
 * trying; once stopped, or after a reload that interrupted a kept approval, it offers Retry under
 * the write's own key (and Discard for a kept one). Dispatch's refusal of that Retry of a kept
 * approval is the column's one alert when it is chosen to receive it (`KeptRetryHold`), even if
 * drawn again for the request while Retry was out (`keptRefusal`). Inside an Inbox the Inbox holds
 * it with the request, under Approve's own subject (`approval:<ask id>`, scope `request-approval`),
 * apart from the answer card's (`AskRetryRefusals`). The request's row says it while the column
 * shows another row. It is the row's one alert only where the hold chooses no surface for the
 * subject (`HeldRetryRefusal.alert`). Later row and column displays are plain text, and the
 * column's kept note offers Retry and Discard.
 */
export function ApprovalRequestReview({
  artifact,
  ask,
  documents,
  onAnswered,
}: {
  artifact: Artifact;
  ask: InboxRow;
  documents: readonly RequestDocument[];
  /** The reader's approval landed; the list selects the next row. */
  onAnswered: (askId: string) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const submitGuard = useSubmitGuard();
  const refusalSurface = useRefusalSurface();
  const formRefusalKey = requestRefusalKey(ask.id);
  const versions = formRefusalVersionsOf(ask);
  const formRefusal = useFormRefusal(formRefusalKey, versions);
  const approveButton = useRef<HTMLButtonElement>(null);
  const keptNotice = useRef<HTMLDivElement>(null);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
  const chipRead = approvalRefusalRead(artifact);
  const chipShowsFormRefusal = chipRead.key === formRefusalKey && chipRead.versions === versions;
  const approve = useOutstandingAnswerWrite<Ask, ApprovePress>(AskAnswerWritesContext, ask.id, {
    drawnFor: approvalSubject(ask.id),
    label: (press) => `Approval of ${press.names}`,
    made: APPROVAL_REQUEST_WORDS.made,
    request: (press) => answerAskRequest(press.ask.id, answerAskInput(press.ask, ["Approve"], "")),
    scope: "request-approval",
    subject: (press) => approvalSubject(press.ask.id),
    onError: (error, press) => {
      if (isSpecFormRefusal(error)) {
        setFormRefusal(requestRefusalKey(press.ask.id), { error, press: press.at });
      }
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        settlePress(press.at);
        // The write restores and refreshes the Inbox. Refresh the documents' approval states too.
        invalidateRequestDocuments(queryClient, press.ask.approval);
      }
    },
    // A refusal for the form of The Spec is kept for the request, which outlives the column
    // (`setFormRefusal`), so it answers `true`: an Inbox holds nothing of it a second time. Its
    // focus permission is the Retry's captured press, never a grant made at refusal time.
    onKeptError: (error, write) => {
      const at = pressOfKeptRetry(queryClient, write.id, refusalSurface, versions);
      if (isSpecFormRefusal(error)) {
        setFormRefusal(formRefusalKey, { error, press: at });
        return true;
      }
      settlePress(at);
      if (error instanceof ApiError && error.code === "ASK_EDITED") {
        invalidateRequestDocuments(queryClient, ask.approval);
      }
      setKeptRefusal({ askId: ask.id, error });
      return false;
    },
    onKeptSuccess: (_result, write) => {
      settlePress(pressOfKeptRetry(queryClient, write.id, refusalSurface, versions));
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      onAnswered(ask.id);
      invalidateRequestReviewReads(queryClient, ask, artifact);
    },
    onSettled: () => submitGuard.release(),
    onSuccess: (_answered, press) => {
      setKeptRefusal(null);
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      onAnswered(press.ask.id);
      invalidateRequestReviewReads(queryClient, press.ask, artifact);
    },
  });
  // A refusal of a press of another scope (an answer card's, `scope`) carries no variables here,
  // so it is not this column's own.
  const ownRefusal =
    approve.error !== null &&
    approve.variables?.ask.id === ask.id &&
    !isSpecFormRefusal(approve.error)
      ? approve.error
      : undefined;
  const keptError =
    keptRefusal !== null && keptRefusal.askId === ask.id ? keptRefusal.error : undefined;
  const refusal = ownRefusal ?? (chipShowsFormRefusal ? undefined : formRefusal) ?? keptError;
  // An Approve of the column's own the reader stopped may have been recorded, and Retry makes
  // that very press again under its key. Every other refusal is Dispatch's, or an error.
  const ownStop =
    ownRefusal === undefined
      ? undefined
      : stoppedNote(approve, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made);
  // Holds Approve while this column's press or any kept Approve of this request is out
  // (`keptPending`), so a press then never sends a second approval under a new key.
  const pending = approve.isPending || approve.keptPending;
  const approveWords = pending ? APPROVAL_REQUEST_WORDS.approving : APPROVAL_REQUEST_WORDS.approve;
  // Inside an Inbox result Approve's words are a box of their own, built again for each
  // generation and each label, so the control the request's outcome draws times its own paint
  // while the button keeps its element and its focus.
  const identifier = useInboxOpenElementTiming();
  return (
    <>
      <ul
        aria-label={APPROVAL_REQUEST_WORDS.documents}
        className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs"
      >
        {documents.map((each) => (
          <RequestDocumentItem {...each} key={each.document.artifact_id} />
        ))}
      </ul>
      {awaitsReview(documents) ? (
        <button
          // While the answer is out Approve is held (`heldPress`): `aria-disabled`, a press of it
          // doing nothing, so the button keeps the focus, where a `disabled` button drops it to
          // the page. A kept Approve of this request that is out holds it the same way.
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
          data-approval-request-approve=""
          ref={approveButton}
          {...heldPress(pending, () =>
            submitGuard.guard(() => {
              setKeptRefusal(null);
              setFormRefusal(formRefusalKey, undefined);
              const button = approveButton.current;
              approve.mutate({
                ask,
                at: pressOn(refusalSurface, versions, (node) => button?.contains(node) === true),
                names: documents.map(({ document }) => document.name).join(" and "),
              });
            })
          )}
          type="button"
        >
          {identifier === undefined ? (
            approveWords
          ) : (
            <InboxOpenTextBox className="block" identifier={identifier} shows={[approveWords]}>
              {approveWords}
            </InboxOpenTextBox>
          )}
        </button>
      ) : null}
      {approve.late === undefined ? null : (
        <LateStatus
          className="basis-full"
          live={approve.late.live}
          onStop={approve.stop}
          stopping={approve.late.stopping}
          text={APPROVAL_REQUEST_WORDS.late}
          tone={textSecondaryOnCanvas}
        />
      )}
      {ownStop !== undefined ? (
        <div className="basis-full min-w-0">
          <QueryError
            message={ownStop}
            onRetry={() => submitGuard.retryLast(approve)}
            retrying={pending}
          />
        </div>
      ) : refusal !== undefined ? (
        <p className={`basis-full text-sm whitespace-pre-line ${dangerText}`} role="alert">
          {approvalFailureMessage(refusal)}
        </p>
      ) : approve.kept === undefined ? null : (
        <KeptWriteNotice
          alert={approve.kept.alert}
          className="basis-full min-w-0"
          message={keptNote(approve.kept, APPROVAL_REQUEST_WORDS.what, APPROVAL_REQUEST_WORDS.made)}
          onDiscard={approve.kept.discard}
          onRetry={() => {
            const kept = approve.kept;
            if (kept === undefined) return;
            // WebKit may focus main, which also holds controls outside this press's place.
            // Moving to one ends Retry's focus permission even if a live update removes it.
            const button = approveButton.current;
            const notice = keptNotice.current;
            pressOn(
              refusalSurface,
              versions,
              (node) => button?.contains(node) === true || notice?.contains(node) === true,
              { id: kept.id, queryClient }
            );
            kept.retry();
          }}
          ref={keptNotice}
        />
      )}
    </>
  );
}
