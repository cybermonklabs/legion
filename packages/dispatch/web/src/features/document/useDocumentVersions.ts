import type { Version } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { versionsNewestFirst } from "../../api/artifact-version";
import { useVersionPages } from "../artifacts/useVersionPages";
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

/** The versions of a document that is read as its row: the newest page at once, the version that
 *  the address names beside it, and older pages as a menu asks for them. `unread` is the read that
 *  a file waits for: its row does not tell the type of a version. */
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
  const read = version === undefined ? pages.read : chosen;
  const unread =
    row !== undefined &&
    row.kind !== "doc" &&
    read?.data === undefined &&
    !(version !== undefined && answeredNotFound(read?.error))
      ? read
      : undefined;
  return { ...pages, unread, versions };
}
