import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";
import { ChevronIcon } from "../../components/DisclosureToggle";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, textMutedOnSurface } from "../../theme/shell-classes";
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { useKeymap } from "../shell/keymap";
import { useMediaQuery } from "../shell/useDialog";
import { issueControlStart } from "./issue-control-look";

export const SIDEBAR_DESKTOP_QUERY = "(min-width: 1280px)";

export function useIssueSidebar() {
  const beside = useMediaQuery(SIDEBAR_DESKTOP_QUERY);
  const sidebarAfter = useMediaQuery(HEADER_SCROLLS_QUERY);
  const sidebarFolds = !beside && !sidebarAfter;
  const [phoneOpen, setPhoneOpen] = useState(true);
  const [foldOpen, setFoldOpen] = useState(false);
  const sidebarOpen = beside || (sidebarAfter ? phoneOpen : foldOpen);
  const setSidebarOpen = sidebarAfter ? setPhoneOpen : setFoldOpen;
  const revealSidebar = useCallback(() => setSidebarOpen(true), [setSidebarOpen]);
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "sidebar",
      keys: "Shift+M",
      label: "Open or close issue properties",
      run: () => setSidebarOpen((open) => !open),
      when: () => !beside,
    },
  ]);
  return { revealSidebar, setSidebarOpen, sidebarAfter, sidebarFolds, sidebarOpen };
}

export function pressSidebarControl(control: HTMLElement, reveal: () => void): void {
  if (control.closest("[hidden]") === null) {
    control.click();
    return;
  }
  reveal();
  requestAnimationFrame(() => {
    if (control.isConnected && control.closest("[hidden]") === null) control.click();
  });
}

export function useSidebarMount(host: HTMLElement | null): HTMLElement {
  const [mount] = useState(() => document.createElement("div"));
  useLayoutEffect(() => {
    host?.append(mount);
    return () => mount.remove();
  }, [host, mount]);
  return mount;
}

/** The attribute the box of the sidebar's groups carries, which the page's other parts find it
 *  by (`dashboard/WaitingList.tsx`, the keys of the new page's labels). */
export const ISSUE_SIDEBAR_ATTRIBUTE = "data-issue-sidebar";

/** The box of the sidebar's groups (`ISSUE_SIDEBAR_ATTRIBUTE`). */
export const ISSUE_SIDEBAR_SELECTOR = `[${ISSUE_SIDEBAR_ATTRIBUTE}]`;

/** A row of the sidebar, by the label it stands under (`SidebarRow`, which writes the mark). */
export function sidebarRowSelector(label: string): string {
  return `[data-sidebar-row="${label}"]`;
}

/** The id of the Code group, which the header's "+N more" pull requests link to
 *  (`HeaderPullRequest.tsx`), as the Review group has its own (`IssueSidebarGroups`). */
export const CODE_GROUP_ID = "issue-sidebar-code";

export const SIDEBAR_GROUPS = [
  "People",
  "Labels",
  "Where it sits",
  "Review",
  "Code",
  "About",
  "History",
] as const;

export type SidebarGroupTitle =
  | (typeof SIDEBAR_GROUPS)[number]
  | "The row you are on"
  | "Your pins";

/**
 * One named group of the issue page's sidebar (the design's Part 2,
 * 11.2): a 12 px heading in sentence case, then its fields. Every group shows even when its
 * values are empty, so the reader learns where each field lives; a rule parts it from the next.
 */
export function SidebarGroup({
  children,
  id,
  ownHeading = true,
  title,
}: {
  children: ReactNode;
  id?: string;
  /** Whether the group draws the heading itself. False where its content draws that heading -
   *  the history's own, which the page's landings and the reader's keys reach
   *  (`IssueHistory`), and the focused row's facts (`FocusedNodeFacts`) - so the group is named
   *  once and holds one heading, not two of the same words. */
  ownHeading?: boolean;
  title: SidebarGroupTitle;
}): ReactNode {
  return (
    <section
      aria-label={title}
      className={`flex min-w-0 flex-col gap-2 border-b pb-4 last:border-b-0 ${borderDefault}`}
      data-sidebar-group={title}
      id={id}
    >
      {ownHeading ? (
        <h2 className={`text-xs leading-4 font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
      ) : null}
      {children}
    </section>
  );
}

type ReportRefusal = (refusal: string | null) => void;

/** The reporter of the row a control is drawn in, which each row below gives its value. */
const RowRefusal = createContext<ReportRefusal | null>(null);

/** Takes the refusal a row holds, named by that row's label, or null once it holds none. */
export type ReportRowRefusal = (label: string, refusal: string | null) => void;

/** Takes a row's refusal, named by that row's label: the page holds them all and its header
 *  says them under its state line while the sidebar is folded away (`useRowRefusals`,
 *  `SidebarFold`). */
export const SidebarRefusals = createContext<ReportRowRefusal | null>(null);

/** A refusal a row of the sidebar holds: the row's label, then the refusal's words. */
export type RefusedRow = readonly [label: string, refusal: string];

/** What the sidebar's rows hold refused, kept by the page that draws the sidebar, so its header
 *  says them under its state line while the sidebar is folded out of sight, where a write refused
 *  in a row would otherwise roll back with no word anywhere (the design's Part 2, 11.6):
 *  `report`, which the rows report through (`SidebarRefusals`), and `rows`, in the order the rows
 *  reported them, which is the order the sidebar draws them. */
export function useRowRefusals(): {
  readonly report: ReportRowRefusal;
  readonly rows: readonly RefusedRow[];
} {
  const [refusals, setRefusals] = useState<Readonly<Record<string, string>>>({});
  const report = useCallback<ReportRowRefusal>((label, refusal) => {
    setRefusals((current) => {
      if ((current[label] ?? null) === refusal) return current;
      const { [label]: _gone, ...rest } = current;
      return refusal === null ? rest : { ...rest, [label]: refusal };
    });
  }, []);
  // The same list while nothing is refused anew lets the header skip a draw that only the
  // page's address changed (`slots/header.tsx`'s `HeaderContents`).
  const rows = useMemo(() => Object.entries(refusals), [refusals]);
  return { report, rows };
}

/** Says, from a control drawn in a row of the sidebar, the words of a write of it that Dispatch
 *  refused, or of a value the control itself refused while that value stands in its row, and null
 *  once none does: the header says them under its state line while the sidebar is folded out of
 *  sight. A stopped write is no refusal, and neither is a value a list refused in its own open
 *  panel, which folding the sidebar away closes. Drawn anywhere else, the control says them in
 *  its own line alone. */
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
      {/* Under its label, every value stands in one line box of the floor a finger is owed,
          whatever it holds: a value of plain words sat 6 px under its label and one holding a
          control 16 px under its own, since the control's box is taller than its words, and the
          rows of one list read as two kinds (the design's Part 5, 21.2 rule 2; the triage's
          item 41). Beside its label, from 761 px up, the value keeps its own height. */}
      <div
        className={`flex min-w-0 flex-wrap items-center gap-2 text-sm max-[760px]:min-h-11 ${textPrimaryOnSurface}`}
      >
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
 * The sidebar where the window has no right column and the design stands it under the header
 * (from 761 to 1279 px, the design's Part 2, 11.2): folded to one line of its group names that a
 * press opens, so the tabs and the first lines of the body show on the first screen.
 * `slot` is the box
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
        className={`${issueControlStart} max-w-full`}
        onClick={() => onOpenChange(!open)}
        type="button"
      >
        <span className="truncate">{groups.join(" · ")}</span>
        <ChevronIcon expanded={open} />
      </button>
      <div className="pt-2" hidden={!open} id={groupsId} ref={slot} />
    </aside>
  );
}
