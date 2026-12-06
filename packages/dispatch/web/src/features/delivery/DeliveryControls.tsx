import { type ReactNode, useMemo, useState } from "react";

import type { DeliveryTimelineWithMeasures } from "../../api/types";
import { ControlRow } from "../../components/ControlRow";
import type { FilterChip } from "../../components/filter-chips";
import { MultiSelect } from "../../components/MultiSelect";
import { useNestedPanels } from "../../components/useNestedPanels";
import { textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import { borderStrong, linkText, surfaceBg } from "../../theme/shell-classes";
import { plural } from "../evals/chart-model";
import {
  FACET_PARAMS,
  type FacetKey,
  type Filters,
  ownEntry,
  PLACEHOLDER_LABELS,
  prCount,
} from "./lib/facets";
import {
  COLUMN_FACETS,
  type ColumnFacet,
  columnFacetValue,
  columnHeader,
  FIXED_FACET_VALUES,
  isColumnFacet,
} from "./PRList";
import { SessionGroupsEditor } from "./SessionGroupsEditor";

/** A facet the one filter panel holds in both views: the four that are no column of the list. */
type PanelFacet = Exclude<FacetKey, ColumnFacet>;

/** The four facets that are no column of the list, so the one trigger of the control row holds
 *  them in both views. */
const PANEL_FACETS: { key: PanelFacet; label: string }[] = [
  { key: "repo", label: "Repository" },
  { key: "session", label: "Session" },
  { key: "priority", label: "Priority" },
  { key: "component", label: "Component" },
];

/** Every facet the timeline narrows by, in the order its panel lists them and its chips are
 *  drawn: the four above, then the five that are columns of the list (`PRList`'s
 *  `COLUMN_FACETS`), each named by its column's header. */
const FACETS: { key: FacetKey; label: string }[] = [
  ...PANEL_FACETS,
  ...COLUMN_FACETS.map((key) => ({ key, label: columnHeader(key) })),
];

const facetLabelClass = `mb-1 block text-xs tracking-wide uppercase ${textMutedOnCanvas}`;
const facetTriggerClass = `flex w-full items-center justify-between rounded border text-left text-xs ${borderStrong} ${surfaceBg} ${textPrimaryOnSurface}`;

/** One facet's searchable checkbox list: "Any <facet>" until something is picked, each value
 *  with its count, the picked values first and then the rest in the order `values` gives. A
 *  facet with no values in the window and nothing picked is not shown. Until the answer for the
 *  address is in (`counts` undefined) a value is drawn with no count: nothing has counted it yet,
 *  a 0 there would say the window holds no such pull request, and the previous answer's count,
 *  kept on screen while the new read is out, would be the last filter's. */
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
  // A selected value comes from the address, so the counts are read by their own keys alone.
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

/**
 * The control bar the merge timeline's controls sit in (`ControlRow`), handed each control as its
 * props: the search box, **Filter** over the facets, and a chip for every value that is on, which
 * the trigger's panel lists at its top too, so every facet can be set and taken off from this bar
 * in either view. The timeline has no **Clear filters**: each chip takes its own value off.
 *
 * The panel holds the four facets that are no column of the list. While the List view is chosen
 * (`columnsDrawn`) the other five belong to the headers of the columns they narrow, where
 * `ColumnFilter` draws them once the list is drawn; on the Timeline no header is there to hold
 * them, so the panel holds all nine. A chip is drawn for every facet that is on, whatever set it
 * (the panel, a column's header or a link), and the trigger counts them all. A chip's press
 * takes its value off the timeline's filters, which every column's filter state is read from, so
 * it comes off the header too.
 *
 * Each facet is counted by Dispatch with every other facet applied and its own ignored, so the
 * counts here are the answer's, never the page's. A value's count is drawn only while the answer
 * on screen is the one for the window, filters and search the address names (`counted`): while a
 * new read is out the previous answer stays on screen, and its counts would be the last filter's.
 * **Edit groups**, at the foot of this panel, opens the session-groups editor under the bar,
 * whose saves refresh `project`'s Evals tab. It lists the sessions of the answer on screen with
 * how many pull requests of the window each is first on, whatever the facets and the search
 * (`sessionPRCounts` in Dispatch's `api/delivery.go`). It draws each one's count under its
 * window's gate (`windowCounted`): where the address names another window, they are the previous
 * window's, and a new facet's or search's read in the same window changes none of them.
 *
 * The row is drawn from the address alone wherever its caller draws it before the first answer
 * (`data` undefined), so a link's narrowing has its chip, its count and its way off while the
 * timeline has nothing else to show. A value is named in the words the answer gives it - an
 * issue's title, a group's or a component's name - only once there is an answer; until then it
 * reads as the address spells it. The panel then draws no count beside a value, since nothing has
 * counted them, and no **Edit groups**, whose editor edits the groups the answer lists, and what
 * it offers depends on the view. On the Timeline it holds all nine facets, so it offers what is
 * picked and Rework's and Deployed's every verdict. In the List it holds only the four facets that
 * are no column; the five that are get their headers only once the list is drawn, with the
 * answer, so until then a value the address picks in one of those comes off by its chip alone.
 */
export function DeliveryControls({
  columnsDrawn,
  counted,
  data,
  filters,
  onFilters,
  project,
  windowCounted,
}: {
  /** Whether the List view is chosen, whose list's headers hold the five facets that are its
   *  columns. */
  columnsDrawn: boolean;
  /** Whether `data` is the answer for the window, filters and search the address names, the
   *  timeline's own gate on its count, and on the panel's. */
  counted: boolean;
  /** The answer the panel counts and names values from; undefined until the first one. */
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
  /** The project whose Evals tab draws the timeline. */
  project: string;
  /** Whether `data` is the answer for the window the address names, whatever its filters and
   *  search: the gate on the session-groups editor's counts, which no facet or search changes. */
  windowCounted: boolean;
}): ReactNode {
  const [panelOpen, setPanelOpen] = useState(false);
  const facetPanel = useNestedPanels<FacetKey>(panelOpen);
  const [editingGroups, setEditingGroups] = useState(false);
  const countsOf = (key: FacetKey) => data?.facet_counts?.[FACET_PARAMS[key]] ?? {};
  // Rework and Deployed offer every verdict in their own order, as their headers do; every other
  // facet offers what the window counts, busiest first.
  const valuesOf = (key: FacetKey): readonly string[] => {
    const fixed = isColumnFacet(key) ? FIXED_FACET_VALUES[key] : undefined;
    if (fixed !== undefined) return fixed;
    const counts = countsOf(key);
    return Object.keys(counts).sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0));
  };
  // How many sub-components each component has in the window's projects: selecting a parent
  // selects them too (the server expands it), and the prototype lists components flat, so the
  // option says so. One walk up from each component counts it under every ancestor, rather than
  // one descendant walk per component as architecture-model.ts's descendantComponents would take.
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
  // A column facet's value reads as its header's filter reads it. Before the first answer an
  // issue has no title to read beside its key, so it reads as its key alone.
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
      return `${title} (includes ${plural(children, "sub-component")})`;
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
                  onClick={() => {
                    setPanelOpen(false);
                    setEditingGroups(true);
                  }}
                  type="button"
                >
                  Edit groups
                </button>
              )}
            </>
          ),
          count: chosen.length,
          label: "Filter",
          onOpenChange: setPanelOpen,
          open: panelOpen,
          stacked: true,
        }}
      />
      {/* What Edit groups opens stands under the bar, outside it: a dialog at the window's
          right edge, so it takes no room in the tab's column. */}
      {editingGroups && data !== undefined ? (
        <SessionGroupsEditor
          counted={windowCounted}
          counts={data.session_pr_counts ?? {}}
          groups={data.session_groups ?? []}
          onClose={() => setEditingGroups(false)}
          project={project}
          titles={data.session_titles ?? {}}
        />
      ) : null}
    </>
  );
}
