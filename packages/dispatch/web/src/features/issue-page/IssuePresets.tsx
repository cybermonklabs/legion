import {
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { type TabDefinition, Tabs } from "../../components/Tabs";
import { useMediaQuery } from "../shell/useDialog";
import { DetailsControl } from "./DetailsControl";
import {
  DETAILS_IN_VIEW_ROW_QUERY,
  FILTER_ROW_ATTRIBUTE,
  HEADER_SCROLLS_QUERY,
} from "./identity-block";
import { presetPath } from "./issue-address";
import { PageButton } from "./PageButton";
import { CONTROL_LABELS, PRESET_NAMES, PRESET_ORDER, type Preset } from "./page-words";
import { useShortcutHelpOpener } from "./shortcut-help-opener";

export type PresetCounts = Readonly<Partial<Record<Preset, number>>>;

export function IssuePresets({
  active,
  counted = true,
  counts,
  issueKey,
  takePress,
}: {
  active: Preset;
  counted?: boolean;
  counts?: PresetCounts;
  issueKey: string;
  takePress?: (preset: Preset, to: string) => boolean;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const openKeys = useShortcutHelpOpener();
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const detailsHere = useMediaQuery(DETAILS_IN_VIEW_ROW_QUERY);
  const room = useRef<HTMLDivElement>(null);
  const line = useRef<HTMLDivElement>(null);
  const fits = useTabsFit(room, line);
  const shown = useShownOnce(counted);
  const press = (preset: Preset) => {
    const to = presetPath(issueKey, preset);
    if (preset === active && pathname === to) return;
    if (takePress?.(preset, to) !== true) navigate(to);
  };
  const tabs: TabDefinition<Preset>[] = PRESET_ORDER.map((preset) => {
    const count = counts?.[preset];
    return count === undefined || count === 0
      ? { id: preset, label: PRESET_NAMES[preset] }
      : { count, id: preset, label: PRESET_NAMES[preset] };
  });
  const named = (preset: Preset): string => {
    const count = counts?.[preset];
    return count === undefined || count === 0
      ? PRESET_NAMES[preset]
      : `${PRESET_NAMES[preset]} ${count}`;
  };
  return (
    <div
      className={`flex h-11 min-w-0 items-stretch gap-2 ${shown ? "" : "invisible"}`}
      {...{ [FILTER_ROW_ATTRIBUTE]: "" }}
    >
      <div className="relative min-w-0 flex-1" data-testid="issue-presets" ref={room}>
        <div
          aria-hidden={fits ? undefined : true}
          className={
            fits
              ? "absolute inset-x-0 bottom-0"
              : "pointer-events-none invisible absolute bottom-0 left-0 w-max"
          }
          inert={!fits}
          ref={line}
        >
          <Tabs
            activeTab={active}
            ariaLabel={CONTROL_LABELS.presets}
            compact
            idPrefix="issue"
            line={false}
            onSelect={press}
            tabs={tabs}
          />
        </div>
        {fits ? null : (
          <div className="absolute inset-y-0 left-0 flex max-w-full items-center">
            <Select<Preset>
              onValueChange={(chosen) => {
                if (chosen !== null) press(chosen);
              }}
              value={active}
            >
              <SelectTrigger
                aria-label={CONTROL_LABELS.presets}
                className="min-w-0 font-semibold"
                sizing="content"
              >
                <SelectValue className="min-w-0 truncate">{() => named(active)}</SelectValue>
                <Icon name="chevron-down" />
              </SelectTrigger>
              <SelectPopup align="start" aria-label={CONTROL_LABELS.presets}>
                {PRESET_ORDER.map((preset) => (
                  <SelectItem key={preset} value={preset}>
                    {named(preset)}
                  </SelectItem>
                ))}
              </SelectPopup>
            </Select>
          </div>
        )}
      </div>
      <div className="flex shrink-0 items-center gap-2">
        {detailsHere ? <DetailsControl variant="secondary" /> : null}
        {phone || openKeys === undefined ? null : (
          <PageButton onClick={openKeys}>{CONTROL_LABELS.keys}</PageButton>
        )}
      </div>
    </div>
  );
}

function useShownOnce(counted: boolean): boolean {
  const [shown, setShown] = useState(counted);
  if (counted && !shown) setShown(true);
  useLayoutEffect(() => {
    if (shown) return;
    const late = window.setTimeout(() => setShown(true), COUNTS_WAIT_MS);
    return () => window.clearTimeout(late);
  }, [shown]);
  return shown;
}

const COUNTS_WAIT_MS = 2000;

function useTabsFit(
  room: RefObject<HTMLDivElement | null>,
  line: RefObject<HTMLDivElement | null>
): boolean {
  const [fits, setFits] = useState(true);
  useLayoutEffect(() => {
    const box = room.current;
    const tabs = line.current;
    if (box === null || tabs === null) return;
    const measure = () => {
      const list = tabs.querySelector<HTMLElement>('[role="tablist"]');
      if (list === null) return;
      const each = [...list.querySelectorAll<HTMLElement>('[role="tab"]')];
      const gap = Number.parseFloat(getComputedStyle(list).columnGap) || 0;
      const needed =
        each.reduce((sum, tab) => sum + tab.getBoundingClientRect().width, 0) +
        gap * Math.max(each.length - 1, 0);
      setFits(needed <= box.getBoundingClientRect().width);
    };
    const sizes = new ResizeObserver(measure);
    sizes.observe(box);
    for (const tab of tabs.querySelectorAll('[role="tab"]')) sizes.observe(tab);
    measure();
    return () => sizes.disconnect();
  }, [room, line]);
  return fits;
}
