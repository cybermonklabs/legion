import { MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";
import { projectsQuery } from "../../api/queries";
import { Chip } from "../../components/Chip";
import type { FilterChip } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { SearchBox } from "../../components/SearchBox";
import { useNestedPanels } from "../../components/useNestedPanels";
import { issueStatuses, statusText } from "../project/board-model";
import {
  type IssuesAcrossParams,
  issuePriorityFilters,
  normalizeLabelFilter,
} from "./issues-across-address";

const VIEWS = [
  { label: "All", value: "all" },
  { label: "Mine", value: "mine" },
  { label: "Triage", value: "triage" },
  { label: "Pinned", value: "pinned" },
] as const;

const GROUPS = [
  { label: "Nothing", value: "" },
  { label: "Project", value: "project" },
  { label: "Status", value: "status" },
  { label: "Priority", value: "priority" },
] as const;
const SORTS = [
  { label: "Board order", value: "rank" },
  { label: "Priority", value: "priority" },
  { label: "Last updated", value: "updated" },
  { label: "Created", value: "created" },
] as const;

const EMPTY_FILTERS = {
  project: [],
  status: [],
  priority: [],
  label: [],
  withoutLabel: [],
  assignee: "",
  subtree: false,
  q: "",
  roots: false,
  parent: "",
} satisfies Partial<IssuesAcrossParams>;

type Change = (patch: Partial<IssuesAcrossParams>, replace?: boolean) => void;
type FilterField = "project" | "status" | "priority" | "label" | "withoutLabel";

interface FilterDefinition {
  readonly field: FilterField;
  readonly label: string;
  readonly options: readonly string[];
  readonly optionLabel?: (value: string) => string;
}

function ParentFilter({ parent, subtree, change }: { parent: string; subtree: boolean; change: Change }) {
  const [whole, setWhole] = useState(subtree);
  const [draft, setDraft] = useState({ applied: parent, key: parent });
  if (draft.applied !== parent) setDraft({ applied: parent, key: parent });
  return (
    <form
      aria-label="Parent filter"
      className="flex w-full min-w-0 flex-wrap items-center gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        change({ parent: draft.key, subtree: whole });
      }}
    >
      <SearchBox
        className="flex-1"
        label="Parent"
        onChange={(key) => setDraft({ applied: parent, key })}
        placeholder="Issue key"
        size="toolbar"
        value={draft.key}
      />
      <Chip
        selected={whole}
        onClick={() => {
          setWhole(!whole);
          if (parent) change({ subtree: !whole });
        }}
        size="toolbar"
      >
        Whole subtree
      </Chip>
      <Button type="submit" variant="secondary-compact">
        Set parent
      </Button>
    </form>
  );
}

export function IssuesAcrossControls({
  address,
  change,
}: {
  address: IssuesAcrossParams;
  change: Change;
}): ReactNode {
  const { data: projects } = useQuery(projectsQuery());
  const projectNames = useMemo(
    () => new Map(projects?.map(({ key, name }) => [key, name])),
    [projects]
  );
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [labelDraft, setLabelDraft] = useState("");
  const [displayOpen, setDisplayOpen] = useState(false);
  const [editingLabel, setEditingLabel] = useState<"label" | "withoutLabel">("label");
  const [person, setPerson] = useState(address.assignee ?? "");
  const labelAtLimit = (address[editingLabel]?.length ?? 0) >= MAX_ISSUE_LABELS;
  const typedLabel = goTrimSpace(labelDraft);
  const labelInvalid = typedLabel !== "" && normalizeLabelFilter(typedLabel) === undefined;
  const labelError = labelInvalid
    ? "This label is too long."
    : typedLabel && labelAtLimit
      ? `Filter by at most ${MAX_ISSUE_LABELS} labels.`
      : null;
  const addLabel = (value: string) => {
    const next = normalizeLabelFilter(value);
    if (next === undefined || labelAtLimit) return;
    change({ [editingLabel]: [...(address[editingLabel] ?? []), next] });
    setLabelDraft("");
  };
  const nested = useNestedPanels<FilterField>(filtersOpen);
  const fields: readonly FilterDefinition[] = [
    {
      field: "project",
      label: "Project",
      options: [...projectNames.keys()].sort(),
      optionLabel: (key) => {
        const name = projectNames.get(key);
        return name ? `${key} · ${name}` : key;
      },
    },
    { field: "status", label: "Status", options: issueStatuses, optionLabel: statusText },
    {
      field: "priority",
      label: "Priority",
      options: issuePriorityFilters,
      optionLabel: (value) => (value === "none" ? "No priority" : `P${value}`),
    },
    { field: "label", label: "Has label", options: address.label },
    { field: "withoutLabel", label: "Does not have label", options: address.withoutLabel ?? [] },
  ];
  const chips: FilterChip[] = fields.flatMap(({ field, label, optionLabel }) => {
    const values = address[field] ?? [];
    if (values.length === 0) return [];
    return [
      {
        key: field,
        label: `${label}: ${values.map((value) => optionLabel?.(value) ?? value).join(", ")}`,
        remove: () => change({ [field]: [] }),
      },
    ];
  });
  if (address.assignee) {
    chips.push({ key: "assignee", label: `Assignee: ${address.assignee}`, remove: () => change({ assignee: "" }) });
  }
  if (address.roots) {
    chips.push({ key: "roots", label: "Roots only", remove: () => change({ roots: false }) });
  }
  if (address.parent) {
    chips.push({
      key: "parent",
      label: `${address.subtree ? "Subtree" : "Parent"}: ${address.parent}`,
      remove: () => change({ parent: "" }),
    });
  }

  return (
    <ControlRow
      chips={chips}
      className="mb-3 max-sm:flex-wrap"
      display={{
        label: "Group and order",
        open: displayOpen,
        onOpenChange: setDisplayOpen,
        sections: [
          {
            id: "group",
            label: "Group by",
            value: address.group ?? "",
            options: GROUPS,
            onChange: (value) => {
              const picked = GROUPS.find((option) => option.value === value);
              if (picked) change({ group: picked.value || undefined });
            },
          },
          {
            id: "order",
            label: "Order by",
            value: address.sort ?? "rank",
            options: SORTS,
            onChange: (value) => {
              const picked = SORTS.find((option) => option.value === value);
              if (picked) change({ sort: picked.value });
            },
          },
        ],
      }}
      clear={chips.length > 0 || address.q ? () => change(EMPTY_FILTERS) : undefined}
      search={{
        label: "Search issues",
        maxLength: null,
        onChange: (q) => change({ q }, true),
        placeholder: "Search issues",
        value: address.q,
      }}
      size="toolbar"
      switch={{
        label: "Issues view",
        onChange: (value) => {
          const picked = VIEWS.find((view) => view.value === value);
          if (picked) change({ view: picked.value });
        },
        parts: VIEWS,
        value: address.view,
      }}
      trigger={{
        count: chips.length,
        onOpenChange: (open) => {
          setFiltersOpen(open);
          if (open) setPerson(address.assignee ?? "");
          if (!open) setLabelDraft("");
        },
        open: filtersOpen,
        stacked: true,
        children: () => (
          <div className="flex min-w-0 flex-col items-start gap-2">
            {fields.map(({ field, label, options, optionLabel }) => {
              const fixed = field === "status" && address.view === "triage";
              const panel = nested(field);
              const labelPicker = field === "label" || field === "withoutLabel";
              return (
                <MultiSelect
                  open={!fixed && panel.open}
                  onOpenChange={(open) => {
                    if (fixed && open) return;
                    if (labelPicker && open) setEditingLabel(field);
                    if (labelPicker && !open) setLabelDraft("");
                    panel.onOpenChange(open);
                  }}
                  ariaDisabled={fixed}
                  createLabel={labelPicker ? (value) => `Add label "${value}"` : undefined}
                  emptyMessage={labelPicker ? "No matching labels." : "No matching options."}
                  error={labelPicker ? labelError : undefined}
                  key={field}
                  label={label}
                  onChange={(values) => change({ [field]: values })}
                  onCreate={labelPicker && !labelInvalid && !labelAtLimit ? addLabel : undefined}
                  onQueryChange={labelPicker ? setLabelDraft : undefined}
                  optionLabel={optionLabel}
                  options={options}
                  searchInvalid={labelPicker && labelInvalid}
                  searchLabel={labelPicker ? "Label name" : `Search ${label.toLowerCase()}`}
                  selected={fixed ? ["triage"] : address[field] ?? []}
                  size="toolbar"
                  triggerAriaLabel={label}
                >
                  {label}
                </MultiSelect>
              );
            })}
            {address.view !== "mine" ? (
              <form
                className="flex w-full min-w-0 flex-wrap items-center gap-2"
                onSubmit={(event) => {
                  event.preventDefault();
                  change({ assignee: person });
                }}
              >
                <SearchBox label="Assignee" placeholder="Email" size="toolbar" value={person} onChange={setPerson} />
                <Button type="submit" variant="secondary-compact">Set assignee</Button>
              </form>
            ) : null}
            <Chip
              onClick={() => change({ roots: !address.roots })}
              selected={address.roots}
              size="toolbar"
            >
              Roots only
            </Chip>
            <ParentFilter
              key={`${address.parent}:${address.subtree === true}`}
              parent={address.parent}
              subtree={address.subtree === true}
              change={change}
            />
          </div>
        ),
      }}
    />
  );
}
