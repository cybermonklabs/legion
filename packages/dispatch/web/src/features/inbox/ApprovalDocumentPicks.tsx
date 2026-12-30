import { Tab, TabList, Tabs } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { AskApprovalDocument, Version } from "../../api/types";
import { StripMeasure } from "../../components/strip-text";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
import { borderDefault } from "../../theme/shell-classes";

export const REQUEST_DOCUMENTS_LABEL = "Document shown";

export const DOCUMENT_READ_FAILED = "Could not open that version of the document.";

export function DocumentName({ name }: { name: string }): ReactNode {
  const tooltips = useTooltips();
  return (
    <TruncatedText className="min-w-0" title={tooltips ? name : undefined}>
      {name}
    </TruncatedText>
  );
}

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
    <Tabs value={shown}>
      <TabList aria-label={REQUEST_DOCUMENTS_LABEL} className="mb-2 border-b-0">
        {documents.map((document) => {
          const version = ` v${document.version}`;
          return (
            <Tab
              className="max-w-full"
              data-approval-document-tab={document.artifact_id}
              key={document.artifact_id}
              onClick={() => onPick(document.artifact_id)}
              value={document.artifact_id}
            >
              <span className="inline-grid min-w-0 *:col-start-1 *:row-start-1">
                <StripMeasure className="truncate font-semibold" text={document.name + version} />
                <span className="flex min-w-0">
                  <DocumentName name={document.name} />
                  <span className="shrink-0 whitespace-pre">{version}</span>
                </span>
              </span>
            </Tab>
          );
        })}
      </TabList>
    </Tabs>
  );
}

export function VersionControl({
  className = "mb-2",
  held = false,
  onPick,
  shown,
  versions,
}: {
  className?: string;
  held?: boolean;
  onPick: (version: number) => void;
  shown: number;
  versions: readonly Version[];
}): ReactNode {
  if (versions.length === 0 && !held) return null;
  const numbers = held ? [shown] : versions.map((version) => version.number);
  return (
    <span className={`ds-press inline-flex max-w-56 min-w-0 ${className}`}>
      {/* biome-ignore lint/plugin/native-control: a native select, which its tests read as an HTMLSelectElement; the design Select opens a popup list, which changes how a version is chosen */}
      <select
        aria-label={`Version ${shown}`}
        className={`ds-control h-7 w-full min-w-0 truncate rounded-md border px-2 text-sm max-md:h-9 touch-floor:h-11 ${borderDefault}`}
        data-approval-version={held ? "held" : ""}
        disabled={held}
        onChange={(event) => onPick(Number(event.target.value))}
        value={shown}
      >
        {numbers.map((number) => (
          <option key={number} value={number}>
            {`Version ${number}`}
          </option>
        ))}
      </select>
    </span>
  );
}
