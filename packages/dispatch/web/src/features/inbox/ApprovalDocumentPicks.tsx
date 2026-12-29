import type { ReactNode } from "react";

import type { AskApprovalDocument, Version } from "../../api/types";
import { activeTabIndicatorBorder, activeTabIndicatorText } from "../../theme/classes";
import { borderDefault, borderTransparent, textMutedOnSurface } from "../../theme/shell-classes";

export const REQUEST_DOCUMENTS_LABEL = "Documents of the request";

export const DOCUMENT_READ_FAILED = "Could not open that version of the document.";

export function DocumentTabs({
  documents,
  onPick,
  shown,
}: {
  documents: readonly AskApprovalDocument[];
  onPick: (artifactId: string) => void;
  shown: string;
}): ReactNode {
  if (documents.length < 2) return null;
  return (
    // biome-ignore lint/plugin/native-control: the document tabs stay plain buttons, each in the Tab order; the design TabList moves focus by arrow keys and draws a rule under the row
    <div aria-label={REQUEST_DOCUMENTS_LABEL} className="mb-2 flex flex-wrap gap-2" role="tablist">
      {documents.map((document) => {
        const selected = document.artifact_id === shown;
        return (
          // biome-ignore lint/plugin/native-control: one of the plain document tabs above; the design Tab stands only in its TabList and draws without the card's corner
          <button
            aria-selected={selected}
            className={`ds-control inline-flex h-7 items-center rounded-md border-b-2 px-2 text-sm max-md:h-9 ${
              selected
                ? `font-semibold ${activeTabIndicatorBorder} ${activeTabIndicatorText}`
                : `${borderTransparent} ${textMutedOnSurface}`
            }`}
            data-approval-document-tab={document.artifact_id}
            key={document.artifact_id}
            onClick={() => onPick(document.artifact_id)}
            role="tab"
            type="button"
          >
            {`${document.name} v${document.version}`}
          </button>
        );
      })}
    </div>
  );
}

export function VersionControl({
  onPick,
  shown,
  versions,
}: {
  onPick: (version: number) => void;
  shown: number;
  versions: readonly Version[];
}): ReactNode {
  if (versions.length === 0) return null;
  return (
    <span className="ds-press mb-2 inline-flex max-w-56 min-w-0">
      {/* biome-ignore lint/plugin/native-control: a native select, which its tests read as an HTMLSelectElement; the design Select opens a popup list, which changes how a version is chosen */}
      <select
        aria-label={`Version ${shown}`}
        className={`ds-control h-7 w-full min-w-0 truncate rounded-md border px-2 text-sm max-md:h-9 ${borderDefault}`}
        data-approval-version=""
        onChange={(event) => onPick(Number(event.target.value))}
        value={shown}
      >
        {versions.map((version) => (
          <option key={version.number} value={version.number}>
            {`Version ${version.number}`}
          </option>
        ))}
      </select>
    </span>
  );
}
