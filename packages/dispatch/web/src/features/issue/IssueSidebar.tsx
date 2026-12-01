import { useQuery } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useMemo,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { issueCollaboratorsQuery } from "../../api/queries";
import { ChevronDownIcon } from "../../components/design-controls";
import { dsGhostHoverOnHead, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";

/** The attribute the box of the sidebar's groups carries, which the page's other parts find it
 *  by (`dashboard/WaitingList.tsx`, the keys of the new page's labels). */
export const ISSUE_SIDEBAR_ATTRIBUTE = "data-issue-sidebar";

/** The sidebar's groups, in the order it draws them (the design's Part 2, 11.2). History is
 *  the new page's: on today's page the Activity tab keeps it. */
export const SIDEBAR_GROUPS = [
  "People",
  "Labels",
  "Where it sits",
  "Review",
  "Code",
  "About",
] as const;

export type SidebarGroupTitle =
  | (typeof SIDEBAR_GROUPS)[number]
  | "History"
  | "The row you are on"
  | "Your pins";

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

type ReportRefusal = (refusal: string | null) => void;

/** The reporter of the row a control is drawn in, which each row below gives its value. */
const RowRefusal = createContext<ReportRefusal | null>(null);

/** Takes a row's refusal, named by that row's label: the header holds them all and says them
 *  under its state line while the sidebar is folded away (`IssueHeader`, `SidebarFold`). */
export const SidebarRefusals = createContext<
  ((label: string, refusal: string | null) => void) | null
>(null);

/** Says, from a control drawn in a row of the sidebar, the words of a write of it that Dispatch
 *  refused, or of a value it refused, while they stand, and null once none does: the header says
 *  them under its state line while the sidebar is folded out of sight. A stopped write is no
 *  refusal. Drawn anywhere else, the control says them in its own line alone. */
export function useSidebarRefusal(refusal: string | null): void {
  const report = useContext(RowRefusal);
  useEffect(() => {
    report?.(refusal);
  }, [report, refusal]);
}

/** One field of a group: its 12 px label, then its value as plain 14 px text beside it, or under
 *  it on a phone, so a long value never wraps in a narrow column. */
export function SidebarRow({ children, label }: { children: ReactNode; label: string }): ReactNode {
  const report = useContext(SidebarRefusals);
  // One reporter per row, kept across renders, so a control's effect runs only when the refusal
  // it holds changes.
  const reportRow = useMemo<ReportRefusal | null>(
    () => (report === null ? null : (refusal) => report(label, refusal)),
    [label, report]
  );
  return (
    <div
      className="grid min-w-0 grid-cols-[7rem_minmax(0,1fr)] items-start gap-x-3 max-[760px]:grid-cols-1 max-[760px]:gap-y-1"
      data-sidebar-row={label}
    >
      <span className={`pt-1 text-xs leading-4 ${textMutedOnSurface}`}>{label}</span>
      <div className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${textPrimaryOnSurface}`}>
        <RowRefusal.Provider value={reportRow}>{children}</RowRefusal.Provider>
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
 * nothing more on load; while that read is out, "Loading…" in the control's place; then how
 * many people and agents worked it, linked to the Collaborators tab, with each person by their
 * login beside the count; and, where the read failed, what failed with its Retry
 * (dispatch://INFRA-6758).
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
  if (query.isPending) return <EmptyValue>Loading…</EmptyValue>;
  if (query.isError) {
    return (
      <>
        <span className={dangerText}>Could not load the collaborators.</span>
        <button
          className={`ds-control inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
          onClick={() => void query.refetch()}
          type="button"
        >
          Retry
        </button>
      </>
    );
  }
  const people = query.data.people ?? [];
  const count = people.length + (query.data.agents ?? []).length;
  return (
    <>
      <Link
        className={`${linkText} ${linkHoverText}`}
        data-sidebar-collaborators=""
        to={`/issues/${issueKey}/collaborators`}
      >
        {count}
      </Link>
      {people.map((person) => (
        <span className={textSecondaryOnSurface} key={person.login}>
          {person.login}
        </span>
      ))}
    </>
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
  groups = SIDEBAR_GROUPS,
  onOpenChange,
  open,
  slot,
}: {
  /** The groups the fold holds, which its line names in order: today's six, and the new
   *  page's seven, History among them. */
  groups?: readonly string[];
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
        className={`ds-control -ml-2 inline-flex h-7 max-w-full items-center gap-2 rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
        onClick={() => onOpenChange(!open)}
        type="button"
      >
        <span className="truncate">{groups.join(" · ")}</span>
        <ChevronDownIcon className={open ? "rotate-180" : undefined} />
      </button>
      <div className="pt-2" hidden={!open} id={groupsId} ref={slot} />
    </aside>
  );
}
