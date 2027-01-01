import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { pagePaperBg } from "../../../theme/classes";
import { pageLineBorder } from "../../../theme/shell-classes";
import { type TreeCounts, treeCountsOf } from "../../conversation-tree/tree-counts";
import type { TreeViewsDrawn } from "../../conversation-tree/tree-here";
import { conversationTreeQuery } from "../../conversation-tree/useConversationTree";
import { useThreadsWaitingRead } from "../../issue-threads/waiting";
import { parseIssuePath } from "../../refs/page-routes";
import { PAGE_INSET } from "../contents-frame";
import { standingDetailsControl } from "../DetailsControl";
import { type FocusFallback, useFocusKeeper } from "../focus-keeper";
import { IssuePresets, type PresetCounts } from "../IssuePresets";
import { HEADER_SCROLLS_QUERY } from "../identity-block";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import { type Filter, filterSignals, type PresetSignal } from "../presets";
import type { SlotProps } from "../slot-props";
import { useIssueKeymap } from "../useIssueKeymap";
import { useFollowing } from "./following";
import { useIssueConversationPage } from "./tree-view";
import { useTakeViewPress, useViewPress } from "./view-press";

const VIEW_ROW_FOCUS_FALLBACKS: readonly FocusFallback[] = [standingDetailsControl];

export function ViewRowSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const { filter } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  return <ViewRowCounts filter={filter} issue={issue} />;
}

type Signals = Readonly<Partial<Record<Filter, PresetSignal>>>;

function viewSignals(
  views: TreeViewsDrawn,
  tree: TreeCounts | undefined,
  written: Readonly<Record<Filter, PresetSignal>> | undefined
): Signals | undefined {
  if (views === "today") return written;
  const plan = written?.plan;
  if (views === "wait") return plan === undefined ? undefined : { plan };
  if (tree === undefined || (views === "both" && written === undefined)) return undefined;
  const counted = (filter: "decisions" | "spec" | "verification"): PresetSignal => ({
    count: tree[filter] + (views === "both" ? (written?.[filter].count ?? 0) : 0),
  });
  return {
    decisions: counted("decisions"),
    ...(plan === undefined ? {} : { plan }),
    spec: counted("spec"),
    verification: counted("verification"),
  };
}

const ViewRowCounts = memo(function ViewRowCounts({
  filter,
  issue,
}: Pick<SlotProps, "issue"> & {
  readonly filter: string;
}): ReactNode {
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const { views } = useIssueConversationPage(issue);
  const treeRead = useQuery({
    ...conversationTreeQuery(issue.key),
    enabled: views === "tree" || views === "both",
    select: treeCountsOf,
  });
  const tree = treeRead.data;
  const written = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || filter === "")
        ? filterSignals(root, filter)
        : undefined,
    [filter, namesHeld, readsHeld, root, viewer]
  );
<<<<<<< HEAD
  const signals = useMemo(
    () => (viewer === undefined ? undefined : viewSignals(views, tree, written)),
    [tree, viewer, views, written]
  );
  const waiting = useWaitingCount(issue.key, issue.project);
  return <ViewRowControls issue={issue} signals={signals} threads={threadsSignal(waiting)} />;
=======
  const signals = useMemo(() => viewSignals(views, tree, written), [tree, views, written]);
  const threads = useThreadsWaitingRead(issue.key, true);
  const counts = useMemo<PresetCounts>(
    () => ({
      artifacts: issue.artifact_count ?? issue.artifacts?.length,
      decisions: signals?.decisions?.count,
      plan: signals?.plan?.count,
      spec: signals?.spec?.count,
      threads,
      verification: signals?.verification?.count,
    }),
    [issue.artifact_count, issue.artifacts?.length, signals, threads]
  );
  const counted =
    views !== "wait" &&
    written !== undefined &&
    (views === "today" || tree !== undefined || treeRead.isError) &&
    threads !== undefined;
  return <ViewRowControls counted={counted} counts={counts} issue={issue} />;
>>>>>>> 8fc21403606 (feat(dispatch): the new page's view row is the app's one Tabs, with the package Select where the eight tabs do not fit (INFRA-1253))
});

function ViewRowControls({
  counted,
  counts,
  issue,
}: Pick<SlotProps, "issue"> & {
  readonly counted: boolean;
  readonly counts: PresetCounts;
}): ReactNode {
  const { hash, pathname, search } = useLocation();
  const following = useFollowing();
  const press = useViewPress(following);
  const takePress = useTakeViewPress();
  const route = parseIssuePath(pathname, search);
  const row = useRef<HTMLDivElement | null>(null);
  useViewRowHeight(row);
  useFocusKeeper(row, VIEW_ROW_FOCUS_FALLBACKS);
  useIssueKeymap(issue.key);
  if (route === undefined) return null;
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const active = press?.preset ?? address.preset;
  return (
    <div
      className={`border-b ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg} max-[761px]:sticky max-[761px]:top-0 max-[761px]:z-(--layer-page-bar)`}
      ref={row}
    >
      <IssuePresets
        active={active}
        counted={counted}
        counts={counts}
        issueKey={issue.key}
        takePress={takePress}
      />
    </div>
  );
}

const VIEW_ROW_HEIGHT_PROPERTY = "--issue-view-row-height";

function useViewRowHeight(ref: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const row = ref.current;
    if (row === null) return;
    const narrow = window.matchMedia(HEADER_SCROLLS_QUERY);
    const publish = () => {
      const stays = getComputedStyle(row).position === "sticky";
      document.documentElement.style.setProperty(
        VIEW_ROW_HEIGHT_PROPERTY,
        `${stays ? Math.round(row.getBoundingClientRect().height) : 0}px`
      );
    };
    const sizes = new ResizeObserver(publish);
    sizes.observe(row);
    narrow.addEventListener("change", publish);
    publish();
    return () => {
      sizes.disconnect();
      narrow.removeEventListener("change", publish);
      document.documentElement.style.removeProperty(VIEW_ROW_HEIGHT_PROPERTY);
    };
  }, [ref]);
}
