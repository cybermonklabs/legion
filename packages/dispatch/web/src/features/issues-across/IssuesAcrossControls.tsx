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
  { label: "Triage", value: "triage" },
  { label: "Pinned", value: "pinned" },
] as const;

const EMPTY_FILTERS = {
  project: [],
  status: [],
  priority: [],
  label: [],
  q: "",
  roots: false,
  parent: "",
} satisfies Partial<IssuesAcrossParams>;

type Change = (patch: Partial<IssuesAcrossParams>, replace?: boolean) => void;
type FilterField = "project" | "status" | "priority" | "label";

interface FilterDefinition {
  readonly field: FilterField;
  readonly label: string;
  readonly options: readonly string[];
  readonly optionLabel?: (value: string) => string;
}

function ParentFilter({ parent, change }: { parent: string; change: Change }) {
  const [draft, setDraft] = useState({ applied: parent, key: parent });
  if (draft.applied !== parent) setDraft({ applied: parent, key: parent });
  return (
    <form
      aria-label="Parent filter"
      className="flex w-full min-w-0 flex-wrap items-center gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        change({ parent: draft.key });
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
  const labelAtLimit = address.label.length >= MAX_ISSUE_LABELS;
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
    change({ label: [...address.label, next] });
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
  ];
  const chips: FilterChip[] = fields.flatMap(({ field, label, optionLabel }) => {
    const values = address[field];
    if (values.length === 0) return [];
    return [
      {
        key: field,
        label: `${label}: ${values.map((value) => optionLabel?.(value) ?? value).join(", ")}`,
        remove: () => change({ [field]: [] }),
      },
    ];
  });
  if (address.roots) {
    chips.push({ key: "roots", label: "Roots only", remove: () => change({ roots: false }) });
  }
  if (address.parent) {
    chips.push({
      key: "parent",
      label: `Parent: ${address.parent}`,
      remove: () => change({ parent: "" }),
    });
  }

  return (
    <ControlRow
      chips={chips}
      className="mb-3"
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
          if (!open) setLabelDraft("");
        },
        open: filtersOpen,
        stacked: true,
        children: () => (
          <div className="flex min-w-0 flex-col items-start gap-2">
            {fields.map(({ field, label, options, optionLabel }) => {
              const fixed = field === "status" && address.view === "triage";
              const panel = nested(field);
              const labelPicker = field === "label";
              return (
                <MultiSelect
                  open={!fixed && panel.open}
                  onOpenChange={(open) => {
                    if (fixed && open) return;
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
                  selected={fixed ? ["triage"] : address[field]}
                  size="toolbar"
                  triggerAriaLabel={label}
                >
                  {label}
                </MultiSelect>
              );
            })}
            <Chip
              onClick={() => change({ roots: !address.roots })}
              selected={address.roots}
              size="toolbar"
            >
              Roots only
            </Chip>
            <ParentFilter parent={address.parent} change={change} />
          </div>
        ),
      }}
    />
  );
}
