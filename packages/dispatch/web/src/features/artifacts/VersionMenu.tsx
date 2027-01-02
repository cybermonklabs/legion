import type { Version } from "@legion/contracts";
import { type ReactNode, useState } from "react";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { MultiSelect } from "../../components/MultiSelect";
import { MoreVersions, type OlderVersions } from "./useVersionPages";

const ALL_VERSIONS = "all";

export function versionLabel(version: Version): string {
  return `Version ${version.number}${version.summary === null ? "" : ` — ${version.summary}`}`;
}

export function VersionMenu({
  approvedVersion,
  hasCurrent,
  label,
  older,
  onOpenChange,
  onPick,
  open,
  value,
  versions,
}: {
  readonly approvedVersion?: number | undefined;
  readonly hasCurrent: boolean;
  readonly label: string;
  readonly older?: OlderVersions | undefined;
  readonly onOpenChange: (open: boolean) => void;
  readonly onPick: (version: number | undefined) => void;
  readonly open: boolean;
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
      afterOptions={<MoreVersions older={older} />}
      emptyMessage="No version matches that."
      label={label}
      mode="single"
      onOpenChange={(next) => {
        if (next) {
          // A list that opened whole stays whole when an older page brings a named version.
          setAll(named.length === 0);
          older?.onScrollEnd?.();
        } else {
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
      onScrollEnd={older?.onScrollEnd}
      open={open}
      optionDetail={(option) => {
        const version = byNumber.get(option);
        if (version === undefined) return undefined;
        const age = relativeTimeLabel(new Date(version.created_at), Date.now());
        return version.number === approvedVersion ? `Approved · ${age}` : age;
      }}
      optionLabel={(option) => {
        if (option === "") return "Current";
        if (option === ALL_VERSIONS) return `All versions (${older?.count ?? versions.length})`;
        const version = byNumber.get(option);
        return version === undefined ? `Version ${option}` : versionLabel(version);
      }}
      options={[
        ...(hasCurrent ? [""] : []),
        ...shown.map((version) => String(version.number)),
        ...(hasMore ? [ALL_VERSIONS] : []),
      ]}
      searchLabel="Search versions"
      unmarkedOption={ALL_VERSIONS}
      value={value === undefined ? "" : String(value)}
      wide
    />
  );
}
