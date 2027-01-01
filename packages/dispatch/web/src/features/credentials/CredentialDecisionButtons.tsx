import { Button } from "@legion/design/ui";
import type { UseMutationResult } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { apiErrorMessage } from "../../api/client";
import type { StateResponse } from "../../api/types";
import { armHeldClick } from "../../components/held-press";
import type { SubmitGuard } from "../../hooks/useSubmitGuard";
import { dangerText } from "../../theme/shell-classes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";

export interface ApprovalButton {
  readonly error: Error | null;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly mutate: () => void;
}

export function CredentialDecisionButtons({
  approve,
  deny,
  submitGuard,
}: {
  approve?: ApprovalButton;
  deny: UseMutationResult<StateResponse | null, Error, void>;
  submitGuard: SubmitGuard;
}): ReactNode {
  const deciding = approve?.isPending === true || deny.isPending;
  return (
    <div className="space-y-2">
      <div className="flex gap-2">
        {approve === undefined ? null : (
          <Button
            onClick={(event) => {
              armHeldClick(event);
              submitGuard.guard(() => approve.mutate());
            }}
            pending={deciding}
            variant="primary"
          >
            {approve.isPending ? "Approving…" : "Approve"}
          </Button>
        )}
        <Button
          onClick={(event) => {
            armHeldClick(event);
            submitGuard.guard(() => deny.mutate());
          }}
          pending={deciding}
        >
          {deny.isPending ? "Denying…" : "Deny"}
        </Button>
      </div>
      {}
      {approve?.isError ? (
        <p className={dangerText}>
          {approve.error instanceof SendStoppedError
            ? stoppedWriteNote("the approval", "made", {
                anew: "Pressing Approve again sends a new approval.",
              })
            : apiErrorMessage(approve.error, "Could not approve this request.")}
        </p>
      ) : null}
      {deny.isError ? (
        <p className={dangerText}>
          {deny.error instanceof SendStoppedError
            ? stoppedWriteNote("the denial", "made", {
                anew: "Pressing Deny again sends a new denial.",
              })
            : apiErrorMessage(deny.error, "Could not deny this request.")}
        </p>
      ) : null}
    </div>
  );
}
