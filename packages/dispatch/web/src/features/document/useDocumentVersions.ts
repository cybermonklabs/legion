import type { Version } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { versionsNewestFirst } from "../../api/artifact-version";
import { useVersionPages } from "../artifacts/useVersionPages";
import { useComparison } from "../artifacts/VersionComparison";
import { versionRead } from "../doc/live-text";
import { answeredNotFound } from "../refs/reference-queries";

const NO_VERSIONS: readonly Version[] = [];

/** The newest version as the document's row tells it, which the header shows until the list of
 *  versions is read. */
function newestOf(row: ArtifactV2): Version | undefined {
  const { latest_version: number, latest_version_at: savedAt, latest_version_size: size } = row;
  if (number === null || savedAt === null) return undefined;
  return {
    authors: null,
    created_at: savedAt,
    named: false,
    number,
    summary: null,
    ...(size === null ? {} : { size }),
  };
}

/** A document that is read as its row, with its versions: the newest page at once, the version
 *  that the address names beside it, and older pages as a menu asks for them. `unread` is the read
 *  of the shown version while it has no answer: a version that is not there has one. */
export function useDocumentVersions(row: ArtifactV2 | undefined, version: number | undefined) {
  const id = row?.id ?? "";
  const chosen = useQuery(versionRead(id, version, row !== undefined));
  const pages = useVersionPages(id, row?.version_count, NO_VERSIONS, true);
  const versions = useMemo(() => {
    const byNumber = new Map<number, Version>();
    for (const known of [row && newestOf(row), chosen.data, ...pages.versions]) {
      if (known !== undefined) byNumber.set(known.number, known);
    }
    return versionsNewestFirst([...byNumber.values()]);
  }, [chosen.data, pages.versions, row]);
  const artifact = useMemo(() => row && { ...row, versions }, [row, versions]);
  const comparison = useComparison(
    artifact,
    version,
    row && {
      afterOptions: pages.afterOptions,
      count: row.version_count,
      onScrollEnd: pages.onScrollEnd,
    }
  );
  const read = version === undefined ? pages.read : chosen;
  const answered =
    read?.data !== undefined || (version !== undefined && answeredNotFound(read?.error));
  return { artifact, comparison, unread: answered ? undefined : read };
}
