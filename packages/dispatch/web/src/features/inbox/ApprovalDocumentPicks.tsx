import type { AskApprovalDocument, Version } from "@legion/contracts";
import { Tab, TabList, Tabs } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { MultiSelect } from "../../components/MultiSelect";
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
      <TabList
        aria-label={REQUEST_DOCUMENTS_LABEL}
        className="mb-2 border-b-0 xl:any-pointer-coarse:mb-4"
      >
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
  const [open, setOpen] = useState(false);
  if (versions.length === 0) return null;
  const numbers = [
    ...new Set([
      shown,
      ...(named === undefined ? [] : [named]),
      ...versions.map(({ number }) => number),
    ]),
  ].sort((left, right) => right - left);
  return (
    <div className="mb-2 flex max-w-56 min-w-0">
      <MultiSelect
        emptyMessage="No version matches that."
        label="Version"
        marks={{ trigger: { "data-approval-version": "" } }}
        mode="single"
        onOpenChange={setOpen}
        onPick={(picked) => {
          if (Number(picked) !== shown) onPick(Number(picked));
        }}
        open={open}
        optionLabel={(number) => `Version ${number}`}
        options={numbers.map(String)}
        searchLabel="Search versions"
        triggerAriaLabel={`Version ${shown}`}
        value={String(shown)}
      />
    </div>
  );
}
