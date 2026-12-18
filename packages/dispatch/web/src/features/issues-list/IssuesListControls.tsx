import { type ReactNode, useMemo, useState } from "react";

import type { IssueSummary } from "../../api/types";
import { Chip } from "../../components/Chip";
import { ControlRow } from "../../components/ControlRow";
import { DisplayMenu } from "../../components/DisplayMenu";
import type { FilterChip } from "../../components/filter-chips";
import { MultiSelect } from "../../components/MultiSelect";
import { SearchBox } from "../../components/SearchBox";
import { secondaryButtonBorder, secondaryButtonText } from "../../theme/shell-classes";
import {
  controlSet,
  defaultListAddress,
  fixedListFilters,
  type ListAddress,
  type ListFilter,
} from "./list-declaration";

const NO_PROJECTS: readonly string[] = [];
const DISPLAY_CONTROLS = [controlSet.group, controlSet.sort] as const;

type Panel = "filters" | typeof controlSet.group.key | typeof controlSet.sort.key;

export interface IssuesListControlsProps {
  readonly address: ListAddress;
  /** The setter returned by useListAddress: each partial change is one pushed history entry. */
  readonly onChange: (next: Partial<ListAddress>) => void;
  /** Only the server's visible_projects supplies project options; neither rows nor a saved
   *  address can offer a project the reader may no longer see. */
  readonly visibleProjects: readonly string[] | null;
  /** Already-held rows supply labels and logins. No control starts a read for its options. */
  readonly rows: readonly Pick<IssueSummary, "assignee" | "labels">[];
}

/** The controls' groups, in order: Views (four pressed-state chips), Filters (the shared
 *  control row's filter panel, removable narrowings and Clear filters), Grouping, and Sort.
 *  The filter panel ends with Roots only, then Parent (an issue key and its scope).
 *  Whole groups move to the next line when they do not fit; the four view chips can wrap
 *  inside their group, and the control row keeps overflowing narrowing chips in its own panel.
 *  Each filter in the panel is one row. Option labels carry no counts.
 *
 *  All values and labels come from controlSet. The Parent key uses the shared search field,
 *  like the issue page's key-taking parent form, without reading an unbounded issue picker.
 *  Preset views expose their fixed controls without making them editable or removable. */
export function IssuesListControls({
  address,
  onChange,
  rows,
  visibleProjects,
}: IssuesListControlsProps): ReactNode {
  const [panel, setPanel] = useState<Panel>();
  const [openFilter, setOpenFilter] = useState<ListFilter["key"] | "parent-scope">();
  const parentKey = address.parent ?? address.ancestor ?? "";
  const [parentDraft, setParentDraft] = useState(parentKey);
  const [drawnParent, setDrawnParent] = useState(parentKey);
  if (drawnParent !== parentKey) {
    setDrawnParent(parentKey);
    setParentDraft(parentKey);
  }
  const [parentScope, setParentScope] = useState<"parent" | "ancestor">("parent");
  const scope = address.ancestor ? "ancestor" : address.parent ? "parent" : parentScope;
  const hierarchy = controlSet.hierarchy;
  const clearHierarchy = { roots: undefined, parent: undefined, ancestor: undefined };
  const labels = useMemo(
    () =>
      [
        ...new Set([
          ...rows.flatMap((row) => row.labels ?? []),
          ...address.label,
          ...address.nolabel,
        ]),
      ]
        .filter((value) => value !== "")
        .sort(),
    [address.label, address.nolabel, rows]
  );
  const assignees = useMemo(
    () =>
      [...new Set([...rows.flatMap((row) => row.assignee ?? []), address.assignee])]
        .filter((value) => value !== "")
        .sort(),
    [address.assignee, rows]
  );
  const fixed = fixedListFilters(address.view);
  const effective = { ...address, ...fixed };
  const fields = controlSet.filters.map((filter) => {
    const value = effective[filter.key];
    const selected = typeof value === "string" ? (value === "" ? [] : [value]) : value;
    let options: readonly string[];
    if ("options" in filter) {
      options = filter.options.map((option) => option.value);
    } else if (filter.key === "project") {
      options = visibleProjects ?? NO_PROJECTS;
    } else if (filter.key === "assignee") {
      options = [
        ...filter.presets.map((option) => option.value),
        ...assignees.filter((value) => !filter.presets.some((option) => option.value === value)),
      ];
    } else {
      options = labels;
    }
    const vocabulary =
      "options" in filter ? filter.options : "presets" in filter ? filter.presets : undefined;
    const optionLabel = (value: string) =>
      vocabulary?.find((option) => option.value === value)?.label ?? value;
    return {
      filter,
      locked: filter.key in fixed,
      optionLabel,
      options,
      selected,
      text: selected.map(optionLabel).join(", "),
    };
  });
  const chips: FilterChip[] = fields
    .filter(({ locked, selected }) => !locked && selected.length > 0)
    .map(({ filter, text }) => ({
      key: filter.key,
      label: `${filter.label}: ${text}`,
      remove: () => onChange({ [filter.key]: defaultListAddress[filter.key] }),
    }));
  if (address.roots) {
    chips.push({
      key: hierarchy.roots.key,
      label: hierarchy.roots.label,
      remove: () => onChange({ roots: undefined }),
    });
  }
  if (parentKey !== "") {
    chips.push({
      key: hierarchy.label,
      label: `${hierarchy.label}: ${parentKey} · ${hierarchy[scope].label}`,
      remove: () => onChange(clearHierarchy),
    });
  }

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <fieldset
        aria-label={controlSet.view.label}
        className="flex min-w-0 max-w-full flex-wrap items-center gap-2"
        data-layout-group="views"
      >
        {controlSet.view.options.map((option) => (
          <Chip
            key={option.value}
            onClick={() => {
              if (option.value !== address.view) onChange({ [controlSet.view.key]: option.value });
            }}
            selected={option.value === address.view}
            size="toolbar"
          >
            {option.label}
          </Chip>
        ))}
      </fieldset>
      <ControlRow
        chips={chips}
        className="max-w-full flex-1 basis-64"
        clear={
          chips.length === 0
            ? undefined
            : () =>
                onChange({
                  ...Object.fromEntries(
                    fields
                      .filter(({ locked }) => !locked)
                      .map(({ filter }) => [filter.key, defaultListAddress[filter.key]])
                  ),
                  ...clearHierarchy,
                })
        }
        size="toolbar"
        trigger={{
          children: () => (
            <div className="flex w-full min-w-0 flex-col gap-2">
              {fields.map(({ filter, locked, optionLabel, options, selected, text }) => {
                const shared = {
                  disabled: locked,
                  emptyMessage: "No matching options.",
                  label: filter.label,
                  onOpenChange: (open: boolean) =>
                    setOpenFilter(open && !locked ? filter.key : undefined),
                  open: !locked && openFilter === filter.key,
                  optionLabel,
                  options,
                  searchLabel: `Search ${filter.label.toLocaleLowerCase()}`,
                  size: "toolbar" as const,
                  triggerAriaLabel: filter.label,
                  triggerTitle: text,
                };
                return filter.multiple ? (
                  <MultiSelect
                    {...shared}
                    key={filter.key}
                    onChange={(selected) => {
                      if (!locked) onChange({ [filter.key]: selected });
                    }}
                    selected={selected}
                  >
                    {text === "" ? filter.label : `${filter.label}: ${text}`}
                  </MultiSelect>
                ) : (
                  <MultiSelect
                    {...shared}
                    key={filter.key}
                    mode="single"
                    onPick={(value) => {
                      if (!locked) onChange({ [filter.key]: value });
                    }}
                    value={effective[filter.key] || undefined}
                  >
                    {text || filter.label}
                  </MultiSelect>
                );
              })}
              <div className="flex min-w-0 flex-wrap items-center gap-2" data-layout-group="roots">
                <Chip
                  onClick={() =>
                    onChange({ ...clearHierarchy, roots: address.roots ? undefined : true })
                  }
                  selected={address.roots === true}
                  size="toolbar"
                >
                  {hierarchy.roots.label}
                </Chip>
              </div>
              <form
                aria-label={hierarchy.label}
                className="flex min-w-0 flex-wrap items-center gap-2"
                data-layout-group="parent"
                onSubmit={(event) => {
                  event.preventDefault();
                  onChange({ ...clearHierarchy, [scope]: parentDraft.trim() || undefined });
                }}
              >
                <SearchBox
                  className="w-40 max-w-full flex-1"
                  label={hierarchy.label}
                  onChange={setParentDraft}
                  size="toolbar"
                  value={parentDraft}
                />
                <DisplayMenu
                  closeOnChoice
                  label={hierarchy.scopeLabel}
                  onOpenChange={(open) => setOpenFilter(open ? "parent-scope" : undefined)}
                  open={openFilter === "parent-scope"}
                  sections={[
                    {
                      id: "parent-scope",
                      onChange: (value) => {
                        if (value !== "parent" && value !== "ancestor") return;
                        setParentScope(value);
                        if (parentKey !== "") onChange({ ...clearHierarchy, [value]: parentKey });
                      },
                      options: [hierarchy.parent, hierarchy.ancestor].map(({ key, label }) => ({
                        value: key,
                        label,
                      })),
                      value: scope,
                    },
                  ]}
                  size="toolbar"
                />
                <button
                  className={`min-h-11 rounded-lg border px-3 py-1 text-sm md:min-h-8 ${secondaryButtonBorder} ${secondaryButtonText}`}
                  type="submit"
                >
                  Set parent
                </button>
              </form>
            </div>
          ),
          label: "Filters",
          onOpenChange: (open) => {
            setPanel(open ? "filters" : undefined);
            setOpenFilter(undefined);
          },
          open: panel === "filters",
        }}
      />
      {DISPLAY_CONTROLS.map((control) => (
        <DisplayMenu
          closeOnChoice
          key={control.key}
          label={control.label}
          onOpenChange={(open) => setPanel(open ? control.key : undefined)}
          open={panel === control.key}
          openOnArrow
          sections={[
            {
              id: control.key,
              onChange: (value) => {
                const option = control.options.find((option) => option.value === value);
                if (option !== undefined) onChange({ [control.key]: option.value });
              },
              options: control.options,
              value: address[control.key],
            },
          ]}
          size="toolbar"
        />
      ))}
    </div>
  );
}
