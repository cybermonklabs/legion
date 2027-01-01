import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useEffect, useId, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";

import type { ExternalLink, IssueChild, IssueDetails } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { Timestamp } from "../../components/list/age";
import { useDelayedFocus } from "../../components/reader-acts";
import { ListMoreControl } from "../../components/ShowMore";
import { pageKindTag } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pressClearanceMore,
} from "../../theme/shell-classes";
import { GitHubLink } from "../issue/GitHubLink";
import { statusRank } from "../project/board-model";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";
import { useUserPreference } from "../shell/userPreference";
import { ChildrenBar, ChildrenCount, childrenCounts, SubtreeCount } from "./children-progress";
import { useListPages } from "./details-leaves";
import { ChildIssueFacts } from "./IssueChildren";
import { NoTooltips } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
import { ADDRESS_FALLBACK_WORDS, CONTROL_LABELS, type Preset } from "./page-words";
import { useFollowing } from "./slots/following";
import { landOnPart } from "./useIssueKeymap";

const SECTION_PRESETS: Readonly<Partial<Record<Preset, true>>> = {
  conversation: true,
  decisions: true,
  plan: true,
  spec: true,
  verification: true,
};

const OTHER_PAGES: Readonly<Partial<Record<IssueRoute["kind"], true>>> = {
  artifact: true,
  artifacts: true,
};

const SECTION_FRAME = `mx-auto mb-3 flex w-full max-w-[1000px] min-w-0 flex-col border-b pb-2 max-[761px]:-mr-1 max-[761px]:-ml-2 max-[761px]:w-auto ${pageLineBorder}`;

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

export function ChildrenSection({
  issue,
  preset,
  route,
}: {
  issue: IssueDetails;
  preset: Preset;
  route: IssueRoute;
}): ReactNode {
  const childIssues = issue.children ?? [];
  const addressed = route.kind === "children";
  useChildrenChord(issue.key, childIssues.length > 0);
  useLandAtAddress(addressed);
  if (!addressed && (SECTION_PRESETS[preset] !== true || OTHER_PAGES[route.kind] === true)) {
    return null;
  }
  if (childIssues.length === 0) return addressed ? <NoChildren /> : null;
  return <ChildrenList addressed={addressed} childIssues={childIssues} key={issue.key} />;
}

function useChildrenChord(issueKey: string, held: boolean): void {
  const navigate = useNavigate();
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "tab-children",
      keys: "t h",
      label: "Move to the issue's children",
      run: () => navigate(buildIssuePath({ key: issueKey, kind: "children" })),
      when: () => held,
    },
  ]);
}

function useLandAtAddress(addressed: boolean): void {
  const watch = useDelayedFocus();
  const following = useFollowing();
  const landingAt = addressed ? following : undefined;
  useEffect(() => {
    if (landingAt !== undefined) landOnPart(watch, "children");
  }, [landingAt, watch]);
}

function NoChildren(): ReactNode {
  return (
    <NoTooltips>
      <section
        aria-label={CONTROL_LABELS.children}
        className={SECTION_FRAME}
        data-testid="issue-children"
      >
        <h2
          className={`text-sm font-semibold ${pageMutedText}`}
          data-children-none=""
          tabIndex={-1}
          {...pageChrome}
        >
          {ADDRESS_FALLBACK_WORDS.children.heading}
        </h2>
      </section>
    </NoTooltips>
  );
}

function ChildrenList({
  addressed,
  childIssues,
}: {
  addressed: boolean;
  childIssues: readonly IssueChild[];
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
              <ChildrenCount counts={counts} />
            </span>
          </DisclosureButton>
          <ChildrenBar childIssues={childIssues} counts={counts} />
          <span className={`text-xs ${pageMutedText}`} data-children-subtree="" {...pageChrome}>
            <SubtreeCount counts={counts} />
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

export function ChildLinks({ links }: { links: readonly ExternalLink[] }): ReactNode {
  if (links.length === 0) return null;
  return (
    <CappedGroup
      className={`flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 ${pressClearanceMore}`}
      label="links"
      name="child-links"
    >
      {links.map((link) => (
        <span className="flex min-w-0 max-w-full items-center" key={link.url}>
          <GitHubLink link={link} />
        </span>
      ))}
    </CappedGroup>
  );
}
