import type { IssueChild } from "@legion/contracts";
import { DisclosureButton } from "@legion/design/ui";
import {
  type ReactNode,
  type Ref,
  type RefObject,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { Timestamp } from "../../components/list/age";
import { useDelayedFocus } from "../../components/reader-acts";
import { ListMoreControl } from "../../components/ShowMore";
import { useUserPreference } from "../../hooks/userPreference";
import { pageKindTag } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { ChildLinks } from "../issue/ChildLinks";
import { keptConversationSwitch } from "../issue/conversation-switch";
import type { IssueOverPanelsProps } from "../issue/issue-frame";
import { statusRank } from "../project/board-model";
import { buildIssuePath, type IssueTab, parseIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { useKeymap } from "../shell/keymap";
import { isPageMainFocus } from "../shell/roving";
import { useListPages } from "./details-leaves";
import { ChildIssueFacts } from "./IssueChildren";
import { NoTooltips } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { childrenCounts, Segments } from "./sidebar/children-progress";
import { useFollowing } from "./slots/following";

const TABS_WITH_CHILDREN: ReadonlySet<IssueTab> = new Set([
  "conversation",
  "spec",
  "verification",
  "decisions",
  "plan",
]);

const TAKES_FOCUS = "a[data-child-link], [data-children-done-toggle], [data-children-none]";

const SECTION_FRAME = `flex w-full min-w-0 flex-col border-b pt-3 pb-2 ${pageLineBorder}`;

function openUnlessFolded(stored: string | null): boolean {
  return stored !== "folded";
}

function foldedUnlessOpened(stored: string | null): boolean {
  return stored === "open";
}

function writeOpen(open: boolean): string {
  return open ? "open" : "folded";
}

function nearerDone(left: IssueChild, right: IssueChild): number {
  return (
    right.subtree_done * Math.max(left.subtree_total, 1) -
      left.subtree_done * Math.max(right.subtree_total, 1) ||
    statusRank(right.status) - statusRank(left.status)
  );
}

/** The issue's children over the panels of its conversation and its documents. */
export function ChildrenSection({ activeTab, issue }: IssueOverPanelsProps): ReactNode {
  const childIssues = issue.children ?? [];
  const { pathname } = useLocation();
  const addressed = parseIssuePath(pathname)?.kind === "children";
  useChildrenChord(issue.key, childIssues.length > 0);
  const section = useLandAtAddress(addressed);
  if (!TABS_WITH_CHILDREN.has(activeTab)) return null;
  if (childIssues.length === 0) return addressed ? <NoChildren section={section} /> : null;
  return <ChildrenList addressed={addressed} childIssues={childIssues} section={section} />;
}

function useChildrenChord(issueKey: string, held: boolean): void {
  const navigate = useNavigate();
  const { search } = useLocation();
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "tab-children",
      keys: "t h",
      label: "Move to the issue's children",
      run: () =>
        navigate({
          pathname: buildIssuePath({ key: issueKey, kind: "children" }),
          search: keptConversationSwitch(search),
        }),
      when: () => held,
    },
  ]);
}

function useLandAtAddress(addressed: boolean): RefObject<HTMLElement | null> {
  const section = useRef<HTMLElement>(null);
  const watch = useDelayedFocus();
  const following = useFollowing();
  const landingAt = addressed ? following : undefined;
  useEffect(() => {
    if (landingAt === undefined) return;
    const landing = watch(
      (into) => isPageMainFocus(into) || section.current?.contains(into) === true
    );
    // The page's main takes the focus after a move to another page, in the same frame.
    const frame = requestAnimationFrame(() => {
      if (!landing.signal.aborted) {
        section.current?.querySelector<HTMLElement>(TAKES_FOCUS)?.focus();
      }
      landing.abort();
    });
    return () => cancelAnimationFrame(frame);
  }, [landingAt, watch]);
  return section;
}

function NoChildren({ section }: { section: Ref<HTMLElement> }): ReactNode {
  return (
    <NoTooltips>
      <section
        aria-label={CONTROL_LABELS.children}
        className={SECTION_FRAME}
        data-testid="issue-children"
        ref={section}
      >
        <h2
          className={`text-sm font-semibold ${pageMutedText}`}
          data-children-none=""
          tabIndex={-1}
          {...pageChrome}
        >
          No child issues
        </h2>
      </section>
    </NoTooltips>
  );
}

function ChildrenList({
  addressed,
  childIssues,
  section,
}: {
  addressed: boolean;
  childIssues: readonly IssueChild[];
  section: Ref<HTMLElement>;
}): ReactNode {
  const [chosenOpen, setOpen] = useUserPreference("issue.children", openUnlessFolded, writeOpen);
  const following = useFollowing();
  const [chosenAt, setChosenAt] = useState<string>();
  const open = (addressed && chosenAt !== following) || chosenOpen;
  const moving = useMemo(
    () => childIssues.filter((child) => child.status !== "done").sort(nearerDone),
    [childIssues]
  );
  const done = useMemo(() => childIssues.filter((child) => child.status === "done"), [childIssues]);
  const counts = useMemo(() => childrenCounts(childIssues), [childIssues]);
  const listId = useId();
  return (
    <NoTooltips>
      <section
        aria-label={CONTROL_LABELS.children}
        className={SECTION_FRAME}
        data-children-open={open ? "" : undefined}
        data-testid="issue-children"
        ref={section}
      >
        <h2
          className={`flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm ${pageInkText}`}
        >
          <DisclosureButton
            aria-controls={open ? listId : undefined}
            data-children-toggle=""
            dense
            onClick={() => {
              setChosenAt(following);
              setOpen(!open);
            }}
            open={open}
            {...pageChrome}
          >
            <span className="font-semibold">
              {CONTROL_LABELS.children} <span {...authorText}>{counts.done}</span>{" "}
              {CONTROL_LABELS.count_of} <span {...authorText}>{counts.total}</span>
            </span>
          </DisclosureButton>
          <Segments
            className="w-12 min-[761px]:w-16"
            done={counts.done}
            moving={counts.moving}
            total={counts.total}
          />
          <span className={`text-xs ${pageMutedText}`} data-children-subtree="" {...pageChrome}>
            {CONTROL_LABELS.whole_tree} <span {...authorText}>{counts.subtree.done}</span>{" "}
            {CONTROL_LABELS.count_of} <span {...authorText}>{counts.subtree.total}</span>
          </span>
        </h2>
        {open ? (
          <div className="mt-1 flex min-w-0 flex-col" id={listId}>
            <ChildRows label={{ "aria-label": CONTROL_LABELS.children }} rows={moving} />
            <DoneChildren rows={done} />
          </div>
        ) : null}
      </section>
    </NoTooltips>
  );
}

function ChildRows({
  label,
  rows,
}: {
  label: { readonly "aria-label": string } | { readonly "aria-labelledby": string };
  rows: readonly IssueChild[];
}): ReactNode {
  const pages = useListPages<HTMLUListElement>();
  if (rows.length === 0) return null;
  return (
    <>
      <ul className="flex min-w-0 flex-col" ref={pages.list} {...label}>
        {rows.slice(0, pages.drawn).map((child) => (
          <ChildRow child={child} key={child.key} />
        ))}
      </ul>
      <ListMoreControl more={pages.more(rows.length)} />
    </>
  );
}

function DoneChildren({ rows }: { rows: readonly IssueChild[] }): ReactNode {
  const [open, setOpen] = useUserPreference("issue.children.done", foldedUnlessOpened, writeOpen);
  const toggle = useId();
  const list = useId();
  if (rows.length === 0) return null;
  return (
    <>
      <div className={`py-1 text-sm ${pageMutedText}`}>
        <DisclosureButton
          aria-controls={open ? list : undefined}
          data-children-done-toggle=""
          dense
          id={toggle}
          onClick={() => setOpen(!open)}
          open={open}
          {...pageChrome}
        >
          <span>
            <span {...authorText}>{rows.length}</span> {CONTROL_LABELS.count_done}
          </span>
        </DisclosureButton>
      </div>
      {open ? (
        <div className="flex min-w-0 flex-col" id={list}>
          <ChildRows label={{ "aria-labelledby": toggle }} rows={rows} />
        </div>
      ) : null}
    </>
  );
}

function ChildRow({ child }: { child: IssueChild }): ReactNode {
  return (
    <li
      className="flex min-w-0 flex-wrap items-baseline gap-x-3 py-1 text-sm"
      data-child-row={child.key}
      data-child-status={child.status}
    >
      <Link
        className={`dispatch-inline-link min-w-0 font-medium [overflow-wrap:anywhere] ${pageInkText}`}
        data-child-link=""
        to={buildIssuePath({ key: child.key, kind: "issue" })}
        {...referenceTriggerProps({ key: child.key, kind: "issue" })}
      >
        <span className={`font-semibold ${pageKindTag.child}`} {...authorText}>
          {child.key}
        </span>
        <span {...pageChrome}> · </span>
        <span {...authorText}>{child.title}</span>
      </Link>
      <ChildIssueFacts child={child} tabStops />
      <span
        className={`text-xs whitespace-nowrap ${pageQuietText}`}
        data-child-done=""
        {...pageChrome}
      >
        <span {...authorText}>{child.subtree_done}</span> {CONTROL_LABELS.count_of}{" "}
        <span {...authorText}>{child.subtree_total}</span> {CONTROL_LABELS.count_done}
      </span>
      <span className={`text-xs ${pageQuietText}`} data-child-active="">
        <Timestamp at={child.active_at} />
      </span>
      <ChildLinks links={child.external_links ?? []} />
    </li>
  );
}
