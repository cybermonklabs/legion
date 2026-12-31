import { Button } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { armHeldClick, refusedFor } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { successText } from "../../theme/classes";
import { dangerText, inputClasses } from "../../theme/shell-classes";
import { useVersionPages } from "../artifacts/useVersionPages";
import { ConnectionDot } from "../doc/ConnectionDot";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { CopyRefButton } from "../refs/CopyRefButton";
import type { DispatchReferenceRoute } from "../refs/routes";

const CLOSED_ISSUE_VERSION_REFUSAL = "This issue is closed. Reopen it to name a version.";

export function SpecToolbar({
  isClosed,
  onShowDiffChange,
  onVersionChange,
  reference,
  showDiff,
  toolbar,
  version,
}: {
  isClosed: boolean;
  onShowDiffChange(next: boolean): void;
  onVersionChange(version: number | null): void;
  reference: DispatchReferenceRoute;
  showDiff: boolean;
  toolbar: DocumentToolbar;
  version: number | undefined;
}): ReactNode {
  const [copyFeedback, setCopyFeedback] = useState<"copied" | "failed" | undefined>(undefined);
  const [versionsOpen, setVersionsOpen] = useState(false);
  const nameRefusal = isClosed ? CLOSED_ISSUE_VERSION_REFUSAL : undefined;
  const shown = version === undefined ? "" : String(version);
  const { afterOptions, onScrollEnd, versions } = useVersionPages(
    toolbar.artifactId,
    toolbar.versionCount,
    toolbar.versions,
    versionsOpen
  );
  const { approvedVersion } = toolbar;
  const numbers = versions.map((item) => item.number);
  const offered =
    approvedVersion === undefined || numbers.includes(approvedVersion)
      ? numbers
      : [...numbers, approvedVersion].sort((left, right) => right - left);
  const versionLabels = new Map(
    versions.map((item) => [
      String(item.number),
      `Version ${item.number}${item.named && item.summary !== null ? ` — ${item.summary}` : ""}`,
    ])
  );
  return (
    <div className="flex w-full min-w-0 flex-wrap items-center gap-2 md:ml-auto md:w-auto xl:any-pointer-coarse:gap-y-4 xl:any-pointer-coarse:py-2">
      {}
      <MultiSelect
        afterOptions={afterOptions}
        emptyMessage="No version matches that."
        label="Version"
        mode="single"
        onOpenChange={setVersionsOpen}
        onPick={(value) => {
          if (value !== shown) onVersionChange(value === "" ? null : Number(value));
        }}
        onScrollEnd={onScrollEnd}
        open={versionsOpen}
        optionDetail={(value) =>
          approvedVersion !== undefined && value === String(approvedVersion)
            ? "Approved"
            : undefined
        }
        optionLabel={(value) =>
          value === "" ? "Current version" : (versionLabels.get(value) ?? `Version ${value}`)
        }
        options={["", ...offered.map(String)]}
        searchLabel="Search versions"
        triggerClassName={`ds-press h-9 min-w-0 max-w-48 rounded-md border px-2 text-left text-sm md:h-7 ${inputClasses(false)}`}
        triggerTextClassName="relative"
        value={shown}
      />
      <Button
        aria-label={toolbar.isNamingVersion ? "Naming version…" : "Name version"}
        onClick={(event) => {
          armHeldClick(event);
          toolbar.requestNamedVersion();
        }}
        pending={toolbar.isNamingVersion}
        {...refusedFor(nameRefusal)}
        variant="ghost"
      >
        {toolbar.isNamingVersion ? "Naming…" : "Name"}
      </Button>
      <ConnectionDot
        artifactId={toolbar.artifactId}
        connection={toolbar.connection}
        pending={toolbar.pending}
      />
      <CopyRefButton route={reference} />
      {version === undefined ? (
        <>
          <Button
            aria-label="Copy link to block"
            onClick={() => {
              void toolbar.copyBlockLink().then(
                (copied) => setCopyFeedback(copied ? "copied" : "failed"),
                () => setCopyFeedback("failed")
              );
            }}
            variant="ghost"
          >
            Copy link
          </Button>
          {copyFeedback === undefined ? null : (
            <span
              className={`text-xs font-medium ${copyFeedback === "copied" ? successText : dangerText}`}
              role="status"
            >
              {copyFeedback === "copied" ? "Copied" : "Copy failed - select the text"}
            </span>
          )}
        </>
      ) : (
        <Button onClick={() => onShowDiffChange(!showDiff)} variant="ghost">
          {showDiff ? "Show version" : "Diff vs current"}
        </Button>
      )}
    </div>
  );
}
