import { type ReactNode, useState } from "react";

import { heldPress } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { successText } from "../../theme/classes";
import {
  dangerText,
  inputClasses,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import { useVersionPages } from "../artifacts/useVersionPages";
import { ConnectionDot } from "../doc/ConnectionDot";
import type { DocumentToolbar } from "../doc/ProofDocument";
import { CopyRefButton } from "../refs/CopyRefButton";
import type { DispatchReferenceRoute } from "../refs/routes";

const toolbarButton = `min-h-11 shrink-0 rounded-lg px-3 py-2 text-sm font-medium md:min-h-8 md:py-1 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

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
  const shown = version === undefined ? "" : String(version);
  const { afterOptions, onScrollEnd, versions } = useVersionPages(
    toolbar.artifactId,
    toolbar.versionCount,
    toolbar.versions,
    versionsOpen
  );
  const versionLabels = new Map(
    versions.map((item) => [
      String(item.number),
      `Version ${item.number}${item.named && item.summary !== null ? ` — ${item.summary}` : ""}`,
    ])
  );
  return (
    <div className="flex w-full min-w-0 flex-wrap items-center gap-2 md:ml-auto md:w-auto">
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
          toolbar.approvedVersion !== undefined && value === String(toolbar.approvedVersion)
            ? "Approved"
            : undefined
        }
        optionLabel={(value) =>
          value === "" ? "Current version" : (versionLabels.get(value) ?? `Version ${value}`)
        }
        options={["", ...versions.map((item) => String(item.number))]}
        searchLabel="Search versions"
        triggerClassName={`min-h-11 min-w-0 max-w-48 rounded border px-2 py-2 text-left text-sm md:min-h-8 md:py-1 ${inputClasses(false)}`}
        value={shown}
      />
      <button
        aria-label={toolbar.isNamingVersion ? "Naming version…" : "Name version"}
        className={`${toolbarButton} ${secondaryButtonDisabledText}`}
        disabled={isClosed}
        {...heldPress(toolbar.isNamingVersion, toolbar.requestNamedVersion)}
        type="button"
      >
        {toolbar.isNamingVersion ? "Naming…" : "Name"}
      </button>
      <ConnectionDot
        artifactId={toolbar.artifactId}
        connection={toolbar.connection}
        pending={toolbar.pending}
      />
      <CopyRefButton route={reference} />
      {version === undefined ? (
        <>
          <button
            aria-label="Copy link to block"
            className={`${toolbarButton} ${secondaryButtonDisabledText}`}
            onClick={() => {
              void toolbar.copyBlockLink().then(
                (copied) => setCopyFeedback(copied ? "copied" : "failed"),
                () => setCopyFeedback("failed")
              );
            }}
            type="button"
          >
            Copy link
          </button>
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
        <button className={toolbarButton} onClick={() => onShowDiffChange(!showDiff)} type="button">
          {showDiff ? "Show version" : "Diff vs current"}
        </button>
      )}
    </div>
  );
}
