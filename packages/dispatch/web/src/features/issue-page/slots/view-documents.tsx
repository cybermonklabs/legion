import { type ReactNode, useEffect, useRef } from "react";

import {
  addressPath,
  copyAddress,
  useAddressNavigate,
  usePageAddress,
} from "../../../lib/page-address";
import { buildIssuePath } from "../../refs/page-routes";
import {
  DocumentsViewBody,
  type DocumentsViewBodyProps,
} from "../documents-view/DocumentsViewBody";
import { NoTooltips } from "../NoTooltips";
import type { ViewSlotProps } from "./stage";

export interface ViewDocumentsSlotProps extends ViewSlotProps {
  /** The host's authoritative owner mode. Unknown owners default to read-only, never writable. */
  readonly ownerMode?: "document" | "node";
  readonly nodeModeWritable?: boolean;
  readonly folderApi?: DocumentsViewBodyProps["folderApi"];
  readonly subscribe?: DocumentsViewBodyProps["subscribe"];
  readonly queryViews?: DocumentsViewBodyProps["queryViews"];
  readonly Rows?: DocumentsViewBodyProps["Rows"];
}

/**
 * Documents and artifact addresses share this slot, so the list keeps its pages and reader folds
 * while an actual resource is open. It reads no outline, and mounts only the canonical editor.
 */
export function ViewDocumentsSlot({
  folderApi,
  issue,
  nodeModeWritable = false,
  onAddressDrawn,
  ownerMode = "document",
  queryViews,
  route,
  Rows,
  subscribe,
}: ViewDocumentsSlotProps): ReactNode {
  const location = usePageAddress();
  const navigate = useAddressNavigate();
  const listSearch = useRef(location.search);
  if (route.kind !== "artifact") listSearch.current = location.search;
  const params = copyAddress(location.search);
  const slug = route.kind === "artifact" ? route.slug : undefined;
  const version = route.kind === "artifact" ? route.version : undefined;
  // A node address belongs to the shell's canonical destination, not a Documents outline copy.
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  const back = () => {
    const query = copyAddress(listSearch.current);
    for (const key of ["v", "ask", "comment", "mark", "comments"]) query.delete(key);
    navigate(addressPath(`/issues/${encodeURIComponent(issue.key)}/documents`, query), {
      replace: false,
    });
  };
  const selectVersion = (next: number | null) => {
    if (slug === undefined) return;
    const query = copyAddress(listSearch.current);
    for (const key of ["v", "ask", "comment", "mark"]) query.delete(key);
    const path = buildIssuePath({ key: issue.key, kind: "artifact", slug });
    if (next !== null) query.set("v", String(next));
    navigate(addressPath(path, query), { replace: false });
  };
  return (
    <NoTooltips>
      <DocumentsViewBody
        askId={params.get("ask") ?? undefined}
        commentId={params.get("comment") ?? undefined}
        folderApi={folderApi}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        key={issue.key}
        nodeModeWritable={nodeModeWritable}
        onBack={back}
        onVersionChange={selectVersion}
        openedSlug={slug}
        ownerMode={ownerMode}
        queryViews={queryViews}
        Rows={Rows}
        subscribe={subscribe}
        version={version}
      />
    </NoTooltips>
  );
}
