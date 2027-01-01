import type { AskApprovalDocument, Version } from "@legion/contracts";
import {
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Tab,
  TabList,
  Tabs,
} from "@legion/design/ui";
import type { ReactNode } from "react";
import { StripMeasure } from "../../components/strip-measure";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";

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
  shownVersion,
}: {
  documents: readonly AskApprovalDocument[];
  onPick: (artifactId: string) => void;
  shown: string;
  shownVersion?: number | undefined;
}): ReactNode {
  if (documents.length < 2) return null;
  return (
    <Tabs value={shown}>
      <TabList aria-label={REQUEST_DOCUMENTS_LABEL} className="mb-2 border-b-0">
        {documents.map((document) => {
          const version = ` v${document.artifact_id === shown ? (shownVersion ?? document.version) : document.version}`;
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
  named,
  onPick,
  shown,
  versions,
}: {
  named?: number | undefined;
  onPick: (version: number) => void;
  shown: number;
  versions: readonly Version[];
}): ReactNode {
  if (versions.length === 0) return null;
  const numbers = [
    ...new Set([
      shown,
      ...(named === undefined ? [] : [named]),
      ...versions.map(({ number }) => number),
    ]),
  ].sort((left, right) => right - left);
  return (
    <div className="mb-2 flex">
      <Select<number>
        onValueChange={(picked) => {
          if (picked !== null && picked !== shown) onPick(picked);
        }}
        value={shown}
      >
        <SelectTrigger
          aria-label={`Version ${shown}`}
          className="max-w-56"
          data-approval-version=""
          sizing="content"
        >
          <SelectValue className="min-w-0 truncate">{`Version ${shown}`}</SelectValue>
          <Icon name="chevron-down" />
        </SelectTrigger>
        <SelectPopup align="start" aria-label="Versions">
          {numbers.map((number) => (
            <SelectItem key={number} value={number}>
              {`Version ${number}`}
            </SelectItem>
          ))}
        </SelectPopup>
      </Select>
    </div>
  );
}
