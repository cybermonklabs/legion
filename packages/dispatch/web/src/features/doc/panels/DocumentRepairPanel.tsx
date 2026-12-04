import type { ReactNode } from "react";

import { useTooltips } from "../../../components/tooltips";
import { pageFailedText } from "../../../theme/classes";
import { dangerText } from "../../../theme/shell-classes";
import {
  ArtifactDropZone,
  ArtifactUploadRow,
  CLOSED_ISSUE_UPLOAD_REFUSAL,
  useArtifactUpload,
} from "../../artifacts/ArtifactUpload";
import type { MarginOwner } from "../../margin/useMarginItems";

export function DocumentRepairPanel({
  artifactName,
  isClosed,
  message,
  owner,
}: {
  artifactName: string;
  isClosed: boolean;
  message: string | undefined;
  owner: MarginOwner;
}): ReactNode {
  const failedText = useTooltips() ? dangerText : pageFailedText;
  // Keep the staged file and the upload state even when admission hides the repair offer.
  const upload = useArtifactUpload(
    owner.kind === "issue" ? { issue: owner.key } : { project: owner.project },
    { name: artifactName, refusal: isClosed ? CLOSED_ISSUE_UPLOAD_REFUSAL : null }
  );
  if (message === undefined) return null;
  return (
    <div className="space-y-3" role="alert">
      <p className={failedText}>{message}</p>
      <p>Upload markdown to replace and repair this document.</p>
      <ArtifactDropZone upload={upload}>
        <ArtifactUploadRow upload={upload} />
      </ArtifactDropZone>
    </div>
  );
}
