import { DOCUMENT_TOO_LARGE_CLOSE_REASON } from "@legion/contracts/dispatch-api-limits";
import type { PendingState } from "@legion/proof-editor/transport";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { KeptEditsLink } from "../kept-edits/KeptEdits";
import { keptEditsPath } from "../kept-edits/kept-rows";
import { useAcknowledgementLate } from "./acknowledgement-late";
import {
  type ConnectionState,
  type RefusedEdits,
  readOnlyNotice,
  refusalNotice,
  unconfirmedNotice,
  unstoredNotice,
} from "./connection";
import { DISPATCH_BUSY, DocumentNotification } from "./DispatchBusy";

export function UnsentEditsLine({
  artifactId,
  busy,
  connection,
  hasConnectionDot,
  pending,
  refused,
}: {
  artifactId: string;
  busy: boolean;
  connection: ConnectionState;
  hasConnectionDot: boolean;
  pending: PendingState | undefined;
  refused: RefusedEdits | undefined;
}): ReactNode {
  const told =
    !hasConnectionDot || refused?.reason === DOCUMENT_TOO_LARGE_CLOSE_REASON ? refused : undefined;
  const refusal = told === undefined ? undefined : refusalNotice(told);
  const late = useAcknowledgementLate(connection, pending);
  const unconfirmed =
    !hasConnectionDot && late && pending !== undefined ? unconfirmedNotice(pending) : undefined;
  const unstored = hasConnectionDot ? undefined : unstoredNotice(pending);
  const readOnly = hasConnectionDot ? undefined : readOnlyNotice(pending);
  const link = `underline ${linkText} ${linkHoverText}`;
  let kept: ReactNode = null;
  if (told !== undefined && told.kept > 0) {
    kept = (
      <Link className={link} to={keptEditsPath(artifactId)}>
        Kept edits
      </Link>
    );
  } else if (!hasConnectionDot && pending !== undefined && pending.kept > 0) {
    kept = <KeptEditsLink artifactId={artifactId} />;
  }
  if (
    !busy &&
    refusal === undefined &&
    unconfirmed === undefined &&
    unstored === undefined &&
    readOnly === undefined &&
    kept === null
  ) {
    return null;
  }
  return (
    <DocumentNotification>
      {busy ? `${DISPATCH_BUSY} ` : null}
      {refusal === undefined ? null : `${refusal} `}
      {unconfirmed === undefined ? null : `${unconfirmed} `}
      {unstored === undefined ? null : `${unstored} `}
      {readOnly === undefined ? null : (
        <>
          <Link className={link} to={keptEditsPath(artifactId, { readOnly: true })}>
            {readOnly}
          </Link>{" "}
        </>
      )}
      {kept}
    </DocumentNotification>
  );
}
