import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../api/queries";
import { ChevronDownIcon } from "../../components/design-controls";
import {
  borderDefault,
  dangerText,
  dsGhostHoverOnHead,
  focusVisibleRing,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textPrimaryOnSurface,
  textSecondaryOnSurface,
} from "../../theme/classes";

/** The sidebar's groups, in the order it draws them (the design's Part 2, 11.2). */
export const SIDEBAR_GROUPS = [
  "People",
  "Labels",
  "Where it sits",
  "Review",
  "Code",
  "About",
] as const;

export type SidebarGroupTitle = (typeof SIDEBAR_GROUPS)[number];

/**
 * One named group of the issue page's sidebar (dispatch://INFRA-6758; the design's Part 2,
 * 11.2): a 12 px heading in sentence case, then its fields. Every group shows even when its
 * values are empty, so the reader learns where each field lives; a rule parts it from the next.
 */
export function SidebarGroup({
  children,
  id,
  title,
}: {
  children: ReactNode;
  id?: string;
  title: SidebarGroupTitle;
}): ReactNode {
  return (
    <section
      aria-label={title}
      className={`flex min-w-0 flex-col gap-2 border-b pb-4 last:border-b-0 ${borderDefault}`}
      data-sidebar-group={title}
      id={id}
    >
      <h2 className={`text-xs leading-4 font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
      {children}
    </section>
  );
}

/** One field of a group: its 12 px label, then its value as plain 14 px text beside it, or under
 *  it on a phone, so a long value never wraps in a narrow column. */
export function SidebarRow({ children, label }: { children: ReactNode; label: string }): ReactNode {
  return (
    <div
      className="grid min-w-0 grid-cols-[7rem_minmax(0,1fr)] items-start gap-x-3 max-[760px]:grid-cols-1 max-[760px]:gap-y-1"
      data-sidebar-row={label}
    >
      <span className={`pt-1 text-xs leading-4 ${textMutedOnSurface}`}>{label}</span>
      <div className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${textPrimaryOnSurface}`}>
        {children}
      </div>
    </div>
  );
}

/** An empty value, said in words ("None", "No one"), as the design language's field form says. */
export function EmptyValue({ children }: { children: string }): ReactNode {
  return <span className={textMutedOnSurface}>{children}</span>;
}

/**
 * The People group's Collaborators (the design's Part 2, 11.2): a control that reads who worked
 * the issue only when it is pressed, through today's Collaborators route, so the page reads
 * nothing more on load; then how many people and agents worked it, linked to the Collaborators
 * tab that lists them (dispatch://INFRA-6758).
 */
export function CollaboratorsValue({ issueKey }: { issueKey: string }): ReactNode {
  const [asked, setAsked] = useState(false);
  const query = useQuery({ ...issueCollaboratorsQuery(issueKey), enabled: asked });
  if (!asked) {
    return (
      <button
        className={`ds-control -ml-2 inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
        data-sidebar-collaborators=""
        onClick={() => setAsked(true)}
        type="button"
      >
        Count them
      </button>
    );
  }
  if (query.isPending) return <EmptyValue>Counting…</EmptyValue>;
  if (query.isError) return <span className={dangerText}>Could not read who worked it.</span>;
  const count = (query.data.people ?? []).length + (query.data.agents ?? []).length;
  return (
    <Link
      className={`${linkText} ${linkHoverText}`}
      data-sidebar-collaborators=""
      to={`/issues/${issueKey}/collaborators`}
    >
      {count}
    </Link>
  );
}

/**
 * The sidebar where the window has no right column and the design stands it under the header
 * (from 761 to 1279 px, the design's Part 2, 11.2): folded to one line of its group names that a
 * press opens, so the tabs and the first lines of the body show on the first screen
 * (dispatch://INFRA-6758; the INFRA-1196 architect's ruling of 2026-11-30). `slot` is the box
 * the header draws the groups into. It stays mounted while folded, so an editor of a group keeps
 * its draft across a fold and a press opens the groups as they were. Whether it is open is the
 * page's (`IssuePage`), so the header's Set the parent opens it with the editor.
 */
export function SidebarFold({
  onOpenChange,
  open,
  slot,
}: {
  onOpenChange: (open: boolean) => void;
  open: boolean;
  slot: (box: HTMLElement | null) => void;
}): ReactNode {
  const groupsId = useId();
  return (
    <aside
      aria-label="Issue properties"
      className={`border-b pb-2 ${borderDefault}`}
      data-issue-sidebar-slot=""
      data-sidebar-fold={open ? "open" : "folded"}
    >
      <button
        aria-controls={groupsId}
        aria-expanded={open}
        className={`ds-control -ml-2 inline-flex h-7 max-w-full items-center gap-2 rounded-md px-2 text-sm outline-none focus-visible:ring-2 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
        onClick={() => onOpenChange(!open)}
        type="button"
      >
        <span className="truncate">{SIDEBAR_GROUPS.join(" · ")}</span>
        <ChevronDownIcon className={open ? "rotate-180" : undefined} />
      </button>
      <div className="pt-2" hidden={!open} id={groupsId} ref={slot} />
    </aside>
  );
}
