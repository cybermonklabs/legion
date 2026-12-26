import { useQuery } from "@tanstack/react-query";
import type { ColumnFiltersState, OnChangeFn, SortingState } from "@tanstack/react-table";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { isDeliveryNotConfigured } from "../../api/client";
import { queryString } from "../../api/paths";
import { deliveryTimelineQuery } from "../../api/queries";
import type { DeliverySessionGroup, DeliveryTimelineWithMeasures } from "../../api/types";
import type { FilterChip } from "../../components/filter-chips";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useSettled } from "../../hooks/useSettled";
import {
  textParam,
  useAddressParams,
  useAddressUpdate,
  useRepeatableAddressParams,
} from "../../lib/page-address";
import {
  dragHandleBg,
  switchOffBg,
  switchOnBg,
  switchThumbBg,
  textMutedOnCanvas,
  textPrimaryOnSurface,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderStrong,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { DeliverySettingsForm } from "./DeliverySettingsForm";
import { DrillDown } from "./DrillDown";
import { DELIVERY_TIMELINE_NOT_LOADED } from "./delivery-words";
import {
  buildColorScale,
  COLOR_COUNT_KEYS,
  COLOR_FACET_OPTIONS,
  type ColorFacet,
} from "./lib/colorScale";
import {
  FACET_KEYS,
  FACET_PARAMS,
  type FacetKey,
  type Filters,
  ownEntry,
  PLACEHOLDER_LABELS,
  prCount,
  priorityValues,
} from "./lib/facets";
import { parentAgentLabel } from "./lib/parentAgent";
import {
  COLUMN_FACETS,
  type ColumnFacet,
  columnFacetValue,
  columnHeader,
  FIXED_FACET_VALUES,
  isColumnFacet,
  SORTABLE_COLUMNS,
} from "./lib/prListColumns";
import {
  DEFAULT_WINDOW_PRESET,
  hasMalformedWindowParams,
  liveWindow,
  readBrush,
  readWindow,
  type WindowChoice,
} from "./lib/window";
import { SessionGroupsEditor } from "./SessionGroupsEditor";
import { SourceFreshness } from "./SourceFreshness";
import { Timeline, type TimelineSelection } from "./Timeline";
import { WINDOW_TRIGGER_SELECTOR, WindowControl } from "./WindowControl";

const PRList = lazy(() =>
  importWhenOnline(() => import("./PRList")).then((module) => ({ default: module.PRList }))
);
type PanelFacet = Exclude<FacetKey, ColumnFacet>;

const SEARCH_DEBOUNCE_MS = 250;

const COLOR_FACETS = COLOR_FACET_OPTIONS.map((option) => option.value);

const DEFAULT_COLOR_BY: ColorFacet = "repo";

const NO_AGENTS: readonly string[] = [];

type Mode = "timeline" | "list";

interface DeliveryView {
  colorBy: ColorFacet;
  lanes: boolean;
  mode: Mode;
  agents: string[];
}

const AGENTS_PARAM = ["agents"] as const;

export interface BrushWindow {
  start: string;
  end: string;
}

interface DeliveryUrlState {
  window: WindowChoice;
  filters: Filters;
  sorting: SortingState;
  view: DeliveryView;
  brush: BrushWindow | null;
}

const DEFAULT_SORT: SortingState = [{ id: "merged", desc: true }];

const SORT_PARAM = textParam();

function readSorting(sorted: string): SortingState {
  const columns = sorted
    .split(",")
    .map((part) => ({ id: part.replace(/^-/, ""), desc: part.startsWith("-") }))
    .filter(({ id }) => SORTABLE_COLUMNS.includes(id));
  return columns.length === 0 ? DEFAULT_SORT : columns;
}

function sortingText(sorting: SortingState): string {
  return sorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
}

function useDeliveryUrlState(): [DeliveryUrlState, (next: DeliveryUrlState) => void] {
  const searchParams = useAddressParams();
  const update = useAddressUpdate();
  const malformedWindow = hasMalformedWindowParams(searchParams);
  const windowChoice = useMemo(() => readWindow(searchParams), [searchParams]);
  useEffect(() => {
    if (!malformedWindow) return;
    update((params) => {
      params.delete("from");
      params.delete("to");
      params.delete("window");
      params.delete("ws");
      params.delete("we");
      return params;
    });
  }, [malformedWindow, update]);
  const search = searchParams.get("q") ?? "";
  const colorByParam = searchParams.get("colorBy");
  const colorBy = COLOR_FACETS.find((facet) => facet === colorByParam) ?? DEFAULT_COLOR_BY;
  const lanes = searchParams.get("lanes") === "1";
  const mode: Mode = searchParams.get("mode") === "list" ? "list" : "timeline";
  const { agents: agentParams } = useRepeatableAddressParams(AGENTS_PARAM);
  const agents = useMemo(() => [...new Set(agentParams)], [agentParams]);
  const view = useMemo(() => ({ colorBy, lanes, mode, agents }), [colorBy, lanes, mode, agents]);
  const ws = searchParams.get("ws");
  const we = searchParams.get("we");
  const brush = useMemo(() => readBrush(ws, we), [ws, we]);
  const malformedBrush = (ws !== null || we !== null) && brush === null;
  useEffect(() => {
    if (!malformedBrush) return;
    update((params) => {
      params.delete("ws");
      params.delete("we");
      return params;
    });
  }, [malformedBrush, update]);
  const sortText = SORT_PARAM.read(searchParams, "sort");
  const sorting = useMemo(() => readSorting(sortText), [sortText]);
  const arrayParams = useRepeatableAddressParams(FACET_KEYS);
  const filters: Filters = useMemo(
    () => ({ ...arrayParams, priority: priorityValues(arrayParams.priority), search }),
    [arrayParams, search]
  );

  const setState = useCallback(
    (next: DeliveryUrlState) => {
      update((params) => {
        if (next.window.kind === "custom") {
          params.set("from", next.window.from);
          params.set("to", next.window.to);
          params.delete("window");
        } else {
          params.delete("from");
          params.delete("to");
          if (next.window.preset === DEFAULT_WINDOW_PRESET) params.delete("window");
          else params.set("window", next.window.preset);
        }
        for (const key of FACET_KEYS) {
          params.delete(key);
          for (const value of next.filters[key]) params.append(key, value);
        }
        const sorted = sortingText(next.sorting);
        SORT_PARAM.write(params, "sort", sorted === sortingText(DEFAULT_SORT) ? "" : sorted);
        if (next.filters.search.trim() === "") params.delete("q");
        else params.set("q", next.filters.search);
        if (next.view.colorBy === DEFAULT_COLOR_BY) params.delete("colorBy");
        else params.set("colorBy", next.view.colorBy);
        if (next.view.lanes) params.set("lanes", "1");
        else params.delete("lanes");
        if (next.view.mode === "list") params.set("mode", "list");
        else params.delete("mode");
        params.delete("agents");
        for (const agent of next.view.agents) params.append("agents", agent);
        if (next.brush === null) {
          params.delete("ws");
          params.delete("we");
        } else {
          params.set("ws", next.brush.start);
          params.set("we", next.brush.end);
        }
        return params;
      });
    },
    [update]
  );

  return [{ window: windowChoice, filters, sorting, view, brush }, setState];
}

function ModeToggle({ mode, onChange }: { mode: Mode; onChange: (mode: Mode) => void }): ReactNode {
  const item = (value: Mode, label: string) => (
    <button
      aria-pressed={mode === value}
      className={`h-8 px-3 text-sm font-medium first:rounded-l-md last:rounded-r-md ${
        mode === value ? `${surfaceMutedBg} ${textPrimaryOnSurfaceMuted}` : textSecondaryOnCanvas
      }`}
      onClick={() => onChange(value)}
      type="button"
    >
      {label}
    </button>
  );
  return (
    <fieldset aria-label="View" className={`mr-4 flex rounded-md border ${borderStrong}`}>
      {item("timeline", "Timeline")}
      <span aria-hidden="true" className={`w-px ${dragHandleBg}`} />
      {item("list", "List")}
    </fieldset>
  );
}

function LanesSwitch({
  checked,
  onChange,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
}): ReactNode {
  return (
    <label className="ml-4 flex cursor-pointer items-center gap-2">
      <button
        aria-checked={checked}
        className={`inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors ${checked ? switchOnBg : switchOffBg}`}
        onClick={() => onChange(!checked)}
        role="switch"
        type="button"
      >
        <span
          className={`block h-4 w-4 rounded-full shadow-lg transition-transform ${switchThumbBg} ${checked ? "translate-x-4.5" : "translate-x-0.5"}`}
        />
      </button>
      <span className={textPrimaryOnCanvas}>Swimlanes</span>
    </label>
  );
}

function OwnColourPicker({
  counted,
  counts,
  groups,
  selected,
  onChange,
}: {
  counted: boolean;
  counts: Readonly<Record<string, number>>;
  groups: readonly DeliverySessionGroup[];
  selected: readonly string[];
  onChange: (next: string[]) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const options = Object.keys(counts)
    .filter((value) => !Object.hasOwn(PLACEHOLDER_LABELS, value))
    .sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0));
  const state = selected.length === 0 ? "every value" : `${selected.length} chosen`;
  const countOf = (value: string) => ownEntry(counts, value) ?? 0;
  return (
    <MultiSelect
      emptyMessage="No matches."
      label="Own colour and lane"
      onChange={onChange}
      onOpenChange={setOpen}
      open={open}
      optionDetail={counted ? (value) => String(countOf(value)) : undefined}
      optionDetailLabel={counted ? (value) => prCount(countOf(value)) : undefined}
      optionLabel={(value) => parentAgentLabel(value, groups)}
      options={[...new Set([...selected, ...options])]}
      searchLabel="Search parent agents…"
      selected={selected}
      size="compact"
      triggerAriaLabel={`Own colour and lane: ${state}`}
      triggerClassName={`flex items-center rounded border text-sm ${borderStrong} ${surfaceBg} ${textPrimaryOnSurface}`}
    >
      <span className="truncate">Own colour: {state}</span>
    </MultiSelect>
  );
}

const PANEL_FACETS: { key: PanelFacet; label: string }[] = [
  { key: "repo", label: "Repository" },
  { key: "session", label: "Session" },
  { key: "priority", label: "Priority" },
  { key: "component", label: "Component" },
];

const FACETS: { key: FacetKey; label: string }[] = [
  ...PANEL_FACETS,
  ...COLUMN_FACETS.map((key) => ({ key, label: columnHeader(key) })),
];

const facetLabelClass = `mb-1 block text-xs tracking-wide uppercase ${textMutedOnCanvas}`;
const facetTriggerClass = `flex w-full items-center justify-between rounded border text-left text-xs ${borderStrong} ${surfaceBg} ${textPrimaryOnSurface}`;

function Facet({
  label,
  values,
  counts,
  selected,
  valueLabel,
  open,
  onOpenChange,
  onChange,
}: {
  label: string;
  values: readonly string[];
  counts: Readonly<Record<string, number>> | undefined;
  selected: readonly string[];
  valueLabel: (value: string) => string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onChange: (next: string[]) => void;
}): ReactNode {
  if (values.length === 0 && selected.length === 0) return null;
  const options = [...new Set([...selected, ...values])];
  const state =
    selected.length === 0 ? `Any ${label.toLowerCase()}` : `${selected.length} selected`;
  const countOf = (value: string) =>
    (counts === undefined ? undefined : ownEntry(counts, value)) ?? 0;
  return (
    <div className="w-full">
      <span className={facetLabelClass}>{label}</span>
      <MultiSelect
        emptyMessage="No matches."
        label={label}
        onChange={onChange}
        onOpenChange={onOpenChange}
        open={open}
        optionDetail={counts === undefined ? undefined : (value) => String(countOf(value))}
        optionDetailLabel={counts === undefined ? undefined : (value) => prCount(countOf(value))}
        optionLabel={valueLabel}
        options={options}
        searchLabel={`Search ${label.toLowerCase()}\u2026`}
        selected={selected}
        size="compact"
        triggerAriaLabel={`${label}: ${state}`}
        triggerClassName={facetTriggerClass}
      >
        <span className="truncate">{state}</span>
      </MultiSelect>
    </div>
  );
}

function DeliveryControls({
  columnsDrawn,
  counted,
  data,
  filters,
  onFilters,
  windowCounted,
}: {
  columnsDrawn: boolean;
  counted: boolean;
  data:
    | Pick<
        DeliveryTimelineWithMeasures,
        | "facet_counts"
        | "components"
        | "issue_titles"
        | "session_groups"
        | "session_titles"
        | "session_pr_counts"
      >
    | undefined;
  filters: Filters;
  onFilters: (next: Filters) => void;
  windowCounted: boolean;
}): ReactNode {
  const [panelOpen, setPanelOpen] = useState(false);
  const facetPanel = useNestedPanels<FacetKey>(panelOpen);
  const [editingGroups, setEditingGroups] = useState(false);
  const countsOf = (key: FacetKey) => data?.facet_counts?.[FACET_PARAMS[key]] ?? {};
  const valuesOf = (key: FacetKey): readonly string[] => {
    const fixed = isColumnFacet(key) ? FIXED_FACET_VALUES[key] : undefined;
    if (fixed !== undefined) return fixed;
    const counts = countsOf(key);
    return Object.keys(counts).sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0));
  };
  const subComponents = useMemo(() => {
    const counts = new Map<string, number>();
    for (const component of Object.values(data?.components ?? {})) {
      const seen = new Set<string>();
      for (let parent = component.parent; parent !== null && !seen.has(parent); ) {
        seen.add(parent);
        counts.set(parent, (counts.get(parent) ?? 0) + 1);
        parent = data?.components?.[parent]?.parent ?? null;
      }
    }
    return counts;
  }, [data?.components]);
  const valueLabel = (key: FacetKey, value: string): string => {
    if (isColumnFacet(key)) {
      if (data === undefined && key === "issue")
        return ownEntry(PLACEHOLDER_LABELS, value) ?? value;
      return columnFacetValue(key, value, {
        issueTitles: data?.issue_titles ?? {},
        sessionGroups: data?.session_groups ?? [],
      });
    }
    const placeholder = ownEntry(PLACEHOLDER_LABELS, value);
    if (placeholder !== undefined) return placeholder;
    if (key === "component") {
      const title = data?.components?.[value]?.title ?? value;
      const children = subComponents.get(value) ?? 0;
      if (children === 0) return title;
      return `${title} (includes ${children} sub-component${children === 1 ? "" : "s"})`;
    }
    return value;
  };
  const chosen: FilterChip[] = FACETS.flatMap(({ key, label }) =>
    filters[key].map((value) => ({
      key: `${key}:${value}`,
      label: `${label}: ${valueLabel(key, value)}`,
      remove: () => onFilters({ ...filters, [key]: filters[key].filter((one) => one !== value) }),
    }))
  );
  const inPanel = columnsDrawn ? PANEL_FACETS : FACETS;
  return (
    <>
      <ControlRow
        chips={chosen}
        search={{
          label: "Search pull requests",
          onChange: (value) => onFilters({ ...filters, search: value }),
          placeholder: "Title or PR id",
          value: filters.search,
        }}
        size="compact"
        trigger={{
          children: () => (
            <>
              {inPanel.map(({ key, label }) => (
                <Facet
                  {...facetPanel(key)}
                  counts={data === undefined || !counted ? undefined : countsOf(key)}
                  key={key}
                  label={label}
                  onChange={(next) => onFilters({ ...filters, [key]: next })}
                  selected={filters[key]}
                  valueLabel={(value) => valueLabel(key, value)}
                  values={valuesOf(key)}
                />
              ))}
              {data === undefined ? null : (
                <button
                  className={`text-xs underline ${linkText}`}
                  onClick={() => setEditingGroups(true)}
                  type="button"
                >
                  Edit groups
                </button>
              )}
            </>
          ),
          count: chosen.length,
          onOpenChange: setPanelOpen,
          open: panelOpen,
          stacked: true,
        }}
      />
      {}
      {editingGroups && data !== undefined ? (
        <SessionGroupsEditor
          counted={windowCounted}
          counts={data.session_pr_counts ?? {}}
          groups={data.session_groups ?? []}
          onClose={() => setEditingGroups(false)}
          titles={data.session_titles ?? {}}
        />
      ) : null}
    </>
  );
}

export function DeliveryPage(): ReactNode {
  useDocumentTitle("Delivery · Dispatch");
  const [state, setState] = useDeliveryUrlState();
  const [selection, setSelection] = useState<TimelineSelection | null>(null);
  const search = useSettled(state.filters.search.trim(), SEARCH_DEBOUNCE_MS);

  const liveQuery = useMemo(() => {
    const values: Record<string, string | string[]> = {};
    if (search !== "") values.q = search;
    for (const key of FACET_KEYS) values[FACET_PARAMS[key]] = [...state.filters[key]];
    return queryString(values);
  }, [state.filters, search]);
  const query = useQuery(
    deliveryTimelineQuery({ kind: "timeline", window: liveWindow(state.window), query: liveQuery })
  );
  const data = query.data;
  const answeredAtRef = useRef(0);
  if (query.dataUpdatedAt > 0) answeredAtRef.current = query.dataUpdatedAt;
  const answeredAt = answeredAtRef.current;
  const viewWindow = JSON.stringify(liveWindow(state.window));
  const answeredWindowRef = useRef<string | null>(null);
  if (data !== undefined && !query.isPlaceholderData) answeredWindowRef.current = viewWindow;

  const activeWindow = useMemo(
    () =>
      state.brush ?? (data === undefined ? null : { start: data.window.from, end: data.window.to }),
    [state.brush, data]
  );
  const shownPRs = useMemo(() => {
    const prs = data?.prs ?? [];
    if (state.brush === null) return prs;
    const startMs = Date.parse(state.brush.start);
    const endMs = Date.parse(state.brush.end);
    return prs.filter((pr) => {
      if (pr.merged_at === null) return false;
      const mergedMs = Date.parse(pr.merged_at);
      return mergedMs >= startMs && mergedMs <= endMs;
    });
  }, [data, state.brush]);
  const waitingMerges = useMemo(
    () => [
      ...(data?.waiting ?? []),
      ...(data?.prs ?? []).filter((pr) => pr.deployed_status !== "not_tracked"),
    ],
    [data]
  );
  const chosenAgents = state.view.colorBy === "parentAgent" ? state.view.agents : NO_AGENTS;
  const colorScale = useMemo(
    () =>
      buildColorScale(
        data?.color_counts?.[COLOR_COUNT_KEYS[state.view.colorBy]] ?? {},
        chosenAgents
      ),
    [data, state.view.colorBy, chosenAgents]
  );
  const allRepos = useMemo(() => Object.keys(data?.color_counts?.repo ?? {}), [data]);

  const drillDownSelection = useMemo((): TimelineSelection | null => {
    if (selection === null) return null;
    if (selection.kind !== "pr") return selection;
    return (data?.prs ?? []).some((pr) => pr.id === selection.id) ? selection : null;
  }, [selection, data]);

  const setView = (view: DeliveryView) => setState({ ...state, view });
  const setFilters = (filters: Filters) => setState({ ...state, filters });

  const columnFilterKey = COLUMN_FACETS.map((key) => `${key}=${state.filters[key].join(",")}`).join(
    "&"
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: `columnFilterKey` stands in for `state.filters`, which is a new object on every address write
  const columnFilters = useMemo<ColumnFiltersState>(
    () =>
      COLUMN_FACETS.flatMap((key) =>
        state.filters[key].length === 0 ? [] : [{ id: key, value: [...state.filters[key]] }]
      ),
    [columnFilterKey]
  );
  const setColumnFilters: OnChangeFn<ColumnFiltersState> = (update) => {
    const next = typeof update === "function" ? update(columnFilters) : update;
    const picked = new Map(next.map((filter) => [filter.id, filter.value as string[]]));
    setFilters({
      ...state.filters,
      author: picked.get("author") ?? [],
      deployed: picked.get("deployed") ?? [],
      issue: picked.get("issue") ?? [],
      parentAgent: picked.get("parentAgent") ?? [],
      rework: picked.get("rework") ?? [],
    });
  };
  const setSorting: OnChangeFn<SortingState> = (update) => {
    const next = typeof update === "function" ? update(state.sorting) : update;
    setState({
      ...state,
      sorting: next.length > 0 ? next : state.sorting.map(({ id }) => ({ id, desc: false })),
    });
  };

  const [notConfigured, setNotConfigured] = useState(false);
  if (query.fetchStatus === "idle" && isDeliveryNotConfigured(query.error) !== notConfigured) {
    setNotConfigured(!notConfigured);
  }
  const generatedLine = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (generatedLine.current?.contains(element) ? generatedLine.current : null),
    (line) => line.closest("header")?.querySelector<HTMLElement>(WINDOW_TRIGGER_SELECTOR) ?? null
  );
  const [colorListOpen, setColorListOpen] = useState(false);
  const drawn = data !== undefined && activeWindow !== null;
  const counted = !query.isPlaceholderData && search === state.filters.search.trim();
  const windowCounted = answeredWindowRef.current === viewWindow;
  return (
    <section
      className="flex flex-col gap-3 xl:h-[calc(100dvh-3rem)] xl:overflow-y-auto"
      tabIndex={-1}
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the header took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the header (`armOnPress`), so the header needs no role of its own. */}
      <header
        className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1"
        {...ARM_ON_PRESS}
        onFocus={noteFocus}
      >
        <h1 className={`text-xl font-bold ${textPrimaryOnCanvas}`}>Delivery timeline</h1>
        {notConfigured ? null : (
          <WindowControl
            onChange={(window) => setState({ ...state, window, brush: null })}
            size="compact"
            value={state.window}
          />
        )}
        {data === undefined ? null : (
          <div className={`text-xs ${textMutedOnCanvas}`} ref={generatedLine}>
            Generated {new Date(answeredAt).toLocaleString()} · window{" "}
            {new Date(data.window.from).toLocaleDateString()}–
            {new Date(data.window.to).toLocaleDateString()}
            {state.brush === null ? null : (
              <button
                className={`ml-3 underline ${linkText}`}
                onClick={() => setState({ ...state, brush: null })}
                type="button"
              >
                clear brush window
              </button>
            )}
          </div>
        )}
      </header>

      {notConfigured ? (
        <section aria-labelledby="delivery-setup-heading">
          <h2
            className={`text-base font-semibold ${textPrimaryOnCanvas}`}
            id="delivery-setup-heading"
          >
            Set up the delivery timeline
          </h2>
          <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
            Once set, this page shows the merged pull requests of the authors you name, the
            production deploys that shipped them, and the pipeline failures in between.
          </p>
          <DeliverySettingsForm initial={null} />
        </section>
      ) : (
        <>
          {data === undefined ? null : (
            <SourceFreshness freshness={data.freshness} readAtMs={answeredAt} />
          )}

          {query.isPending ? <p className={textMutedOnCanvas}>Loading delivery timeline…</p> : null}
          {query.isError ? (
            <QueryError
              message={DELIVERY_TIMELINE_NOT_LOADED}
              onRetry={() => void query.refetch()}
              retrying={query.isFetching}
            />
          ) : null}

          {drawn ? (
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <ModeToggle
                mode={state.view.mode}
                onChange={(mode) => setView({ ...state.view, mode })}
              />
              <div className={`flex items-center gap-2 ${textMutedOnCanvas}`}>
                {}
                <span aria-hidden="true">Color merges by</span>
                <MultiSelect
                  emptyMessage="No choice matches that."
                  label="Color merges by"
                  mode="single"
                  onOpenChange={setColorListOpen}
                  onPick={(picked) => {
                    const colorBy = COLOR_FACETS.find((facet) => facet === picked);
                    if (colorBy !== undefined && colorBy !== state.view.colorBy) {
                      setView({ ...state.view, colorBy });
                    }
                  }}
                  open={colorListOpen}
                  optionLabel={(facet) =>
                    COLOR_FACET_OPTIONS.find((option) => option.value === facet)?.label
                  }
                  options={COLOR_FACETS}
                  searchLabel="Search color choices"
                  size="compact"
                  triggerClassName={`rounded border text-left ${surfaceMutedBg} ${borderStrong} ${textPrimaryOnCanvas}`}
                  value={state.view.colorBy}
                />
              </div>
              {state.view.colorBy === "parentAgent" ? (
                <OwnColourPicker
                  counted={windowCounted}
                  counts={data.color_counts?.parent_agent ?? {}}
                  groups={data.session_groups ?? []}
                  onChange={(agents) => setView({ ...state.view, agents })}
                  selected={state.view.agents}
                />
              ) : null}
              {state.view.mode === "timeline" ? (
                <LanesSwitch
                  checked={state.view.lanes}
                  onChange={(lanes) => setView({ ...state.view, lanes })}
                />
              ) : null}
              <span className={`ml-4 ${textMutedOnCanvas}`}>
                {counted
                  ? `${prCount(shownPRs.length)} in current filter/window`
                  : "Counting PRs in current filter/window…"}
              </span>
            </div>
          ) : null}

          <DeliveryControls
            columnsDrawn={state.view.mode === "list"}
            counted={counted}
            data={data}
            filters={state.filters}
            onFilters={setFilters}
            windowCounted={windowCounted}
          />

          {drawn ? (
            <div className="flex flex-1 flex-col gap-4 xl:flex-row">
              <div className="flex h-[75dvh] min-h-[28rem] min-w-0 flex-col xl:h-auto xl:flex-1">
                {state.view.mode === "timeline" ? (
                  <Timeline
                    chosen={chosenAgents}
                    colorBy={state.view.colorBy}
                    colorScale={colorScale}
                    components={data.components ?? {}}
                    filters={state.filters}
                    lanes={state.view.lanes}
                    onBrush={(brush) => setState({ ...state, brush })}
                    onSelect={setSelection}
                    prs={shownPRs}
                    runs={data.runs ?? []}
                    sessionGroups={data.session_groups ?? []}
                    waiting={waitingMerges}
                    window={activeWindow}
                  />
                ) : (
                  <Suspense fallback={<p className={textMutedOnCanvas}>Loading list…</p>}>
                    <PRList
                      allRepos={allRepos}
                      colorBy={state.view.colorBy}
                      colorScale={colorScale}
                      columnFilters={columnFilters}
                      counted={counted}
                      facetCounts={data.facet_counts ?? {}}
                      issueTitles={data.issue_titles ?? {}}
                      onColumnFiltersChange={setColumnFilters}
                      onSelect={(id) => setSelection({ kind: "pr", id })}
                      onSelectRun={(id) => setSelection({ kind: "deploy", id })}
                      onSortingChange={setSorting}
                      prs={shownPRs}
                      selectedId={selection?.kind === "pr" ? selection.id : undefined}
                      sessionGroups={data.session_groups ?? []}
                      sorting={state.sorting}
                    />
                  </Suspense>
                )}
              </div>
              <DrillDown
                components={data.components ?? {}}
                onClose={() => setSelection(null)}
                prs={data.prs ?? []}
                runs={data.runs ?? []}
                selection={drillDownSelection}
                sessionGroups={data.session_groups ?? []}
                sessionTitles={data.session_titles ?? {}}
              />
            </div>
          ) : null}
        </>
      )}
    </section>
  );
}
