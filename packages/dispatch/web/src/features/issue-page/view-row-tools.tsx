import type { ReactNode } from "react";
import { parsePath, useLocation, useNavigate } from "react-router-dom";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import type { Artifact } from "../../api/types";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { useFollowRecord } from "./chip-return";
import {
  type OpenedAddress,
  useOpenDocument,
  useOpenedDocument,
  useOpenedFromDocuments,
  useOutlineAddress,
} from "./document-address";
import { issueAddress } from "./issue-address";
import type { Preset } from "./page-words";
import { drawsOutline } from "./presets";
import type { SlotProps } from "./slot-props";
import { useFollowing } from "./slots/following";
import { useDocumentToolbars } from "./useDocumentToolbars";
import { VersionControl } from "./VersionControl";

/** What part N hands the view row's `IssuePresets` beside part D's props (its R3, R4). */
export interface ViewRowTools {
  /** The control on in place of the document address's own preset (part N's R4): Documents where
   *  a document is drawn in place of the outline that no chip opened (`useOpenedFromDocuments`),
   *  and the view a chip was pressed under where a chip opened it (`ChipRecord.address`). The
   *  row's own `active` stands everywhere else, so this is given only where it differs. */
  readonly active?: Preset;
  readonly filter: string;
  /** How the box writes `?q=`; not given on Documents, which draws no Filter (part N's R4), nor on
   *  Dashboard (Dashboard's spec) or Threads, which draw no outline, so the row draws no box there
   *  and still carries the words to the control pressed next. */
  readonly onFilterChange?: (next: string) => void;
  readonly toolbar: ReactNode;
}

/**
 * How the filter by words writes `?q=`, the words it holds (part N's R4): in place, keeping the
 * rest of the address, by a replace marked with the following the words were typed in
 * (`slots/following.ts`), so the stage never swaps a view for the outline while the reader types
 * (decision 368). The mark keeps the location's `outline`, the address it goes back to, and a
 * document a chip opened - the one document beside which the row draws the box - keeps the chip's
 * record (`carry`), so it stays the chip's while the reader types. No words take `?q=` out, as
 * Escape's `words-clear` does (`escape-order.ts`).
 */
export function useWriteWords(issueKey: string): (words: string) => void {
  const navigate = useNavigate();
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  const outline = useOutlineAddress(issueKey);
  const { carry } = useFollowRecord();
  return (words) => {
    const query = new URLSearchParams(search);
    if (words === "") query.delete("q");
    else query.set("q", words);
    const rest = query.toString();
    const to = `${pathname}${rest === "" ? "" : `?${rest}`}${hash}`;
    carry(to);
    navigate(to, { replace: true, state: { outline, words: following } });
  };
}

/** The view control of the address a chip was pressed at (`ChipRecord.address`), parsed the way
 *  the page parses its own address, or undefined where that address names no route of the issue. */
function chipPreset(address: string, specSlug: string | undefined): Preset | undefined {
  const { hash = "", pathname = "", search = "" } = parsePath(address);
  const route = parseIssuePath(pathname, search);
  return route === undefined ? undefined : issueAddress(route, search, hash, specSlug).preset;
}

/**
 * The view row's two small controls, as `IssuePresets` props (part N's R3, R4): the filter by
 * words, which writes `?q=` in place (`useWriteWords`); and the version control, which reads the
 * opened document's versions, else the view's document's, else is not drawn. Below 1024 px the row
 * draws the two in the Outline sheet (`slots/view-row.tsx`). Documents is on while its list is
 * drawn, and while a document is drawn in place of the outline that no chip opened
 * (`useOpenedFromDocuments`, spec version 112): one the list opened, a cold load of its address,
 * and one a link outside every row or an in-page navigation opened, each of which goes back
 * through the list. A document a chip opened keeps the control that was on, and goes back to the
 * chip's row. On, Documents draws no Filter, and neither do Dashboard and Threads. With them, the
 * document the address opens (`useOpenedDocument`), which the row reads too and which is no prop
 * of `IssuePresets`.
 */
export function useViewRowTools(
  props: SlotProps
): ViewRowTools & { readonly opened: OpenedAddress | undefined } {
  const { issue, route } = props;
  const navigate = useNavigate();
  const { hash, pathname, search } = useLocation();
  const spec = primarySpec(issue);
  const address = issueAddress(route, search, hash, spec?.slug);
  const opened = useOpenedDocument(issue, route);
  const { record } = useFollowRecord();
  const openedFromDocuments = useOpenedFromDocuments();
  const openDocument = useOpenDocument(issue.key);
  const { diffs, showDiff, toolbars } = useDocumentToolbars();
  // Documents is on while a document is drawn that goes back through its list, as it is while
  // the list is. A chip's document keeps the view the chip was pressed under, never Documents.
  const documentsOn =
    address.preset === "documents" || (opened !== undefined && openedFromDocuments);
  const chipView =
    opened !== undefined && record?.row !== undefined
      ? chipPreset(record.address, spec?.slug)
      : undefined;
  const activePreset = documentsOn
    ? "documents"
    : chipView !== undefined && chipView !== "documents"
      ? chipView
      : address.preset;
  const isClosed = issue.closed_at !== null;
  const onFilterChange = useWriteWords(issue.key);
  // A document opened at a version of its own: its own address at that version, which goes back
  // where the location it leaves goes back (`useOpenDocument`): a version picked in an opened
  // document, where the document does; the comparison under a view, to the view's own address.
  const openDocumentAt = (artifact: Artifact, version: number | undefined) =>
    openDocument(
      buildIssuePath({ key: issue.key, kind: "artifact", slug: artifact.slug, version })
    );
  // The document a view's version control reads while the outline or a view is drawn (R3): the
  // document of the view's role. The Decisions view has no document of its role, and with no
  // view on no version control is drawn.
  const viewDocument = (
    {
      conversation: undefined,
      dashboard: undefined,
      decisions: undefined,
      documents: undefined,
      plan: roleDocument(issue, "plan"),
      spec,
      threads: undefined,
      verification: roleDocument(issue, "verification"),
    } as const
  )[address.preset];
  const openedDocument = opened?.artifact?.kind === "doc" ? opened.artifact : undefined;
  // Each document's control is its own (`key`), so a version list opened, a copy's line or a
  // naming of one document does not stand over the next one the reader moves to.
  const toolbar =
    openedDocument !== undefined ? (
      <VersionControl
        artifact={openedDocument}
        isClosed={isClosed}
        key={openedDocument.id}
        onShowDiffChange={(next) => showDiff(openedDocument.id, next)}
        onVersionChange={(version) => {
          showDiff(openedDocument.id, false);
          openDocumentAt(openedDocument, version ?? undefined);
        }}
        showDiff={diffs.has(openedDocument.id)}
        toolbar={toolbars.get(openedDocument.id)}
        version={opened?.route.version}
      />
    ) : opened === undefined && viewDocument !== undefined ? (
      <VersionControl
        artifact={viewDocument}
        isClosed={isClosed}
        key={viewDocument.id}
        // Nothing in the view is the document's text to draw a comparison over, so the
        // comparison opens the document at the pinned version with its changes drawn.
        onShowDiffChange={(next) => {
          showDiff(viewDocument.id, next);
          if (next) openDocumentAt(viewDocument, address.version);
        }}
        // A version picked in a view pins the view's address to it (`?v=`), and keeps its words
        // filter; the fragment is a node of the version the reader is leaving.
        onVersionChange={(version) => {
          const query = new URLSearchParams(search);
          if (version === null) query.delete("v");
          else query.set("v", String(version));
          const rest = query.toString();
          navigate(`${pathname}${rest === "" ? "" : `?${rest}`}`);
        }}
        showDiff={false}
        toolbar={toolbars.get(viewDocument.id)}
        version={address.version}
      />
    ) : undefined;
  return {
    ...(activePreset !== address.preset ? { active: activePreset } : {}),
    filter: address.filter,
    ...(drawsOutline(activePreset) ? { onFilterChange } : {}),
    opened,
    toolbar,
  };
}
