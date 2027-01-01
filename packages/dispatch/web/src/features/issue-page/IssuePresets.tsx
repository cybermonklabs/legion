import {
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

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
  counts,
  issueKey,
  takePress,
}: {
  active: Preset;
  counts?: PresetCounts;
  issueKey: string;
  takePress?: (preset: Preset, to: string) => boolean;
}): ReactNode {
  const navigate = useNavigate();
  const openKeys = useShortcutHelpOpener();
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  const detailsHere = useMediaQuery(DETAILS_IN_VIEW_ROW_QUERY);
  const room = useRef<HTMLDivElement>(null);
  const line = useRef<HTMLDivElement>(null);
  const fits = useTabsFit(room, line);
  const press = (preset: Preset) => {
    const to = presetPath(issueKey, preset);
    if (preset === active) return;
    if (takePress?.(preset, to) !== true) navigate(to);
  };
  const tabs: TabDefinition<Preset>[] = PRESET_ORDER.map((preset) => {
    const count = counts?.[preset];
    const countRoom = COUNTED.has(preset);
    return count === undefined || count === 0
      ? { countRoom, id: preset, label: PRESET_NAMES[preset] }
      : { count, countRoom, id: preset, label: PRESET_NAMES[preset] };
  });
  const named = (preset: Preset): string => {
    const count = counts?.[preset];
    return count === undefined || count === 0
      ? PRESET_NAMES[preset]
      : `${PRESET_NAMES[preset]} ${count}`;
  };
  return (
    <div className="flex h-11 min-w-0 items-stretch gap-2" {...{ [FILTER_ROW_ATTRIBUTE]: "" }}>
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

const COUNTED: ReadonlySet<Preset> = new Set<Preset>([
  "spec",
  "verification",
  "decisions",
  "plan",
  "threads",
  "artifacts",
]);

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
