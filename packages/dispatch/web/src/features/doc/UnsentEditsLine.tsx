import { DOCUMENT_TOO_LARGE_CLOSE_REASON } from "@legion/contracts/dispatch-api-limits";
import type { PendingState } from "@legion/proof-editor/transport";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { KeptEditsLink } from "../kept-edits/KeptEdits";
import { keptEditsPath } from "../kept-edits/kept-rows";
import { type RefusedEdits, readOnlyNotice, refusalNotice } from "./connection";
import { DISPATCH_BUSY, DocumentNotification } from "./DispatchBusy";

export function UnsentEditsLine({
  artifactId,
  busy,
  hasConnectionDot,
  pending,
  refused,
}: {
  artifactId: string;
  busy: boolean;
  hasConnectionDot: boolean;
  pending: PendingState | undefined;
  refused: RefusedEdits | undefined;
}): ReactNode {
  const told =
    !hasConnectionDot || refused?.reason === DOCUMENT_TOO_LARGE_CLOSE_REASON ? refused : undefined;
  const refusal = told === undefined ? undefined : refusalNotice(told);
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
  if (!busy && refusal === undefined && readOnly === undefined && kept === null) {
    return null;
  }
  return (
    <DocumentNotification>
      {busy ? `${DISPATCH_BUSY} ` : null}
      {refusal === undefined ? null : `${refusal} `}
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
