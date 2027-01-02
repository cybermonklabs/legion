import type { IssueDetails } from "@legion/contracts";
import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { apiErrorMessage } from "../../api/client";
import { ACTION_BOUND_MS } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { ClaimChip } from "../../components/list/holder";
import { useFocusHandOff, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { pageQuietText } from "../../theme/shell-classes";
import { endedWithoutVerdict, writeFailure } from "../writes/keyed-write";
import { useRefusalOfSubject } from "../writes/useKeyedWrite";
import { DetailsErrorLine, useSaidFailure } from "./details-error";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { OpensDetailsAt } from "./sidebar/refusal-opens";
import type { IssueHeaderWrites } from "./useIssueHeaderWrites";

export const RELEASE_FAILED = "Could not release this claim.";

export function IssueClaimControl({
  issue,
  writes,
}: {
  issue: IssueDetails;
  writes: Pick<IssueHeaderWrites, "releaseClaim">;
}): ReactNode {
  const { releaseClaim } = writes;
  const press = useSubmitGuard();
  const held =
    issue.claim === null
      ? null
      : JSON.stringify([issue.claim.actor.kind, issue.claim.actor.id, issue.claim.at]);
  const [pressedOn, setPressedOn] = useState(held);
  const onHeld = pressedOn === held;
  useRefusalOfSubject(releaseClaim, () => onHeld);
  const said = useSaidFailure(releaseClaim);
  const failure = onHeld ? said : null;
  const words =
    failure === null
      ? undefined
      : writeFailure(
          failure,
          "the release of this claim",
          "made",
          releaseFailedLine(apiErrorMessage(failure.error, ""))
        );
  const releaseControl = useRef<HTMLButtonElement>(null);
  const none = useRef<HTMLSpanElement>(null);
  const pressed = useRef(false);
  const openUntil = useRef<number | undefined>(undefined);
  const released = useRef<RefObject<boolean>>({
    get current() {
      const until = openUntil.current;
      return pressed.current && (until === undefined || Date.now() <= until);
    },
    set current(press: boolean) {
      pressed.current = press;
      openUntil.current = undefined;
    },
  }).current;
  useLayoutEffect(() => {
    if (held !== null && held !== pressedOn) released.current = false;
  }, [held, pressedOn, released]);
  const retry = useRetryHandOff(() => (onHeld ? releaseControl.current : null));
  const claimLeft = useFocusHandOff(() => none.current, released);
  const release = (ending?: unknown) => {
    if (releaseClaim.isPending) return;
    setPressedOn(held);
    press.guard(() => {
      released.current = true;
      const callbacks = {
        onError: (refusal: Error) => {
          if (endedWithoutVerdict(refusal)) openUntil.current = openEndingBound();
          else released.current = false;
        },
        onSettled: () => press.release(),
      };
      if (ending instanceof Error) releaseClaim.retryOf(issue.key, ending, callbacks);
      else releaseClaim.mutate(issue.key, callbacks);
    });
  };
  if (issue.claim === null) {
    return (
      <span className={`outline-none ${pageQuietText}`} ref={none} tabIndex={-1} {...pageChrome}>
        {CONTROL_LABELS.none}
      </span>
    );
  }
  return (
    <div className="contents" ref={claimLeft}>
      <ClaimChip author claim={issue.claim} inRow liveness={issue} />
      <PaletteScope name="page">
        <TextButton
          aria-label={`Release the claim on ${issue.key}`}
          onClick={(event) => {
            armHeldClick(event);
            release();
          }}
          pending={releaseClaim.isPending}
          ref={releaseControl}
          {...pageChrome}
        >
          {releaseClaim.isPending ? ANSWER_LINES.saving_release : CONTROL_LABELS.release_claim}
        </TextButton>
      </PaletteScope>
      {failure === null || words === undefined ? null : <OpensDetailsAt row="claim" />}
      {failure === null || words === undefined ? null : (
        <DetailsErrorLine
          failure={failure.count}
          message={words.message}
          onRetry={words.retryable ? () => release(failure.error) : undefined}
          refused={releaseClaim.isPending ? ANSWER_LINES.saving_release : undefined}
          {...retry}
        />
      )}
    </div>
  );
}

function openEndingBound(endedAt: number = Date.now()): number {
  return endedAt + ACTION_BOUND_MS;
}

function releaseFailedLine(reason: string): string {
  return reason === "" ? RELEASE_FAILED : `${RELEASE_FAILED} ${reason}`;
}
