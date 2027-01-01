import { useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { whoAmIQuery } from "../../../api/queries";
import { pagePaperBg } from "../../../theme/classes";
import { pageLineBorder } from "../../../theme/shell-classes";
import { parseIssuePath } from "../../refs/page-routes";
import { OutlineSheet } from "../contents-frame";
import { standingDetailsControl } from "../DetailsControl";
import { type FocusFallback, useFocusKeeper } from "../focus-keeper";
import { IssuePresets } from "../IssuePresets";
import { HEADER_SCROLLS_QUERY } from "../identity-block";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import { PAGE_INSET } from "../page-inset";
import { type Filter, filterSignals, type PresetSignal } from "../presets";
import type { SlotProps } from "../slot-props";
import { useWaitingCount } from "../threads/ThreadList";
import { useIssueKeymap } from "../useIssueKeymap";
import { useFollowing } from "./following";
import { useTakeViewPress, useViewPress } from "./view-press";

const VIEW_ROW_FOCUS_FALLBACKS: readonly FocusFallback[] = [standingDetailsControl];

export function ViewRowSlot({
  contentsPaned,
  issue,
  route,
}: SlotProps & { readonly contentsPaned: boolean }): ReactNode {
  const { hash, search } = useLocation();
  const { filter } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  return <ViewRowCounts contentsPaned={contentsPaned} filter={filter} issue={issue} />;
}

const ViewRowCounts = memo(function ViewRowCounts({
  contentsPaned,
  filter,
  issue,
}: Pick<SlotProps, "issue"> & {
  readonly contentsPaned: boolean;
  readonly filter: string;
}): ReactNode {
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const signals = useMemo(
    () =>
      readsHeld && viewer !== undefined && (namesHeld || filter === "")
        ? filterSignals(root, filter)
        : undefined,
    [filter, namesHeld, readsHeld, root, viewer]
  );
  const waiting = useWaitingCount(issue.key, issue.project);
  return (
    <ViewRowControls
      contentsPaned={contentsPaned}
      issue={issue}
      signals={signals}
      threads={threadsSignal(waiting)}
    />
  );
});

function ViewRowControls({
  contentsPaned,
  issue,
  signals,
  threads,
}: Pick<SlotProps, "issue"> & {
  readonly contentsPaned: boolean;
  readonly signals: Readonly<Record<Filter, PresetSignal>> | undefined;
  readonly threads: PresetSignal | undefined;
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
  const outlined = !contentsPaned && active === "conversation";
  return (
    <div
      className={`border-b ${PAGE_INSET} ${pageLineBorder} ${pagePaperBg} max-[761px]:sticky max-[761px]:top-0 max-[761px]:z-(--layer-page-bar)`}
      ref={row}
    >
      <IssuePresets
        active={active}
        asMenu={outlined}
        issueKey={issue.key}
        signals={signals}
        takePress={takePress}
        threads={threads}
      >
        {outlined ? <OutlineSheet slot={{ issue, route }} /> : null}
      </IssuePresets>
    </div>
  );
}

function threadsSignal(count: number | undefined): PresetSignal | undefined {
  return count === undefined || count === 0 ? undefined : { count, unit: "new_replies" };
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
