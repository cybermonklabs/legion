import { type ReactNode, useState } from "react";

import type { Version } from "../../api/types";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { MultiSelect } from "../../components/MultiSelect";
import { inputClasses } from "../../theme/shell-classes";

const ALL_VERSIONS = "all";

export function versionLabel(version: Version): string {
  return `Version ${version.number}${version.summary === null ? "" : ` — ${version.summary}`}`;
}

export function VersionMenu({
  afterOptions,
  approvedVersion,
  hasCurrent,
  label,
  onOpenChange,
  onPick,
  onScrollEnd,
  open,
  triggerClassName,
  value,
  versions,
}: {
  readonly afterOptions?: ReactNode;
  readonly approvedVersion?: number | undefined;
  readonly hasCurrent: boolean;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly onPick: (version: number | undefined) => void;
  readonly onScrollEnd?: (() => void) | undefined;
  readonly open: boolean;
  readonly triggerClassName: string;
  readonly value: number | undefined;
  readonly versions: readonly Version[];
}): ReactNode {
  const [all, setAll] = useState(false);
  const [searching, setSearching] = useState(false);
  const byNumber = new Map(versions.map((version) => [String(version.number), version]));
  const named = versions.filter((version) => version.named);
  const rest = versions.filter((version) => !version.named);
  const shown =
    all || searching || named.length === 0
      ? [...named, ...rest]
      : [...named, ...rest.filter((version) => version.number === value)];
  const hasMore = shown.length < versions.length;

  return (
    <MultiSelect
      afterOptions={hasMore ? undefined : afterOptions}
      emptyMessage="No version matches that."
      label={label}
      mode="single"
      onOpenChange={(next) => {
        if (!next) {
          setAll(false);
          setSearching(false);
        }
        onOpenChange(next);
      }}
      onPick={(picked) => {
        if (picked === ALL_VERSIONS) {
          setAll(true);
          onOpenChange(true);
          return;
        }
        onPick(picked === "" ? undefined : Number(picked));
      }}
      onQueryChange={(query) => setSearching(query.trim() !== "")}
      onScrollEnd={onScrollEnd}
      open={open}
      optionDetail={(option) => {
        const version = byNumber.get(option);
        if (version === undefined) return undefined;
        const age = relativeTimeLabel(new Date(version.created_at), Date.now());
        return version.number === approvedVersion ? `Approved · ${age}` : age;
      }}
      optionLabel={(option) => {
        if (option === "") return "Current";
        if (option === ALL_VERSIONS) return `All versions (${versions.length})`;
        const version = byNumber.get(option);
        return version === undefined ? `Version ${option}` : versionLabel(version);
      }}
      options={[
        ...(hasCurrent ? [""] : []),
        ...shown.map((version) => String(version.number)),
        ...(hasMore ? [ALL_VERSIONS] : []),
      ]}
      searchLabel="Search versions"
      triggerClassName={`min-h-11 min-w-0 rounded-md border px-2 py-2 text-left text-sm font-normal md:min-h-7 md:py-0.5 any-pointer-coarse:min-h-11 ${inputClasses(true)} ${triggerClassName}`}
      value={value === undefined ? "" : String(value)}
      wide
    />
  );
}
