import { type ReactNode, useMemo, useState } from "react";

import type { IssueSummary } from "../../api/types";
import { Chip } from "../../components/Chip";
import type { FilterChip } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { SearchBox } from "../../components/SearchBox";
import { issueProject } from "../../lib/issue-key";
import { issueStatuses, statusLabel } from "../project/board-model";
import type { IssuesAcrossParams } from "./issues-across-address";

const VIEWS = [
  { label: "Mine", value: "mine" },
  { label: "Triage", value: "triage" },
  { label: "Pinned", value: "pinned" },
  { label: "All", value: "all" },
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
const PRIORITIES = ["0", "1", "2", "3", "none"];
const STATUS_NAMES = new Map<string, string>(
  issueStatuses.map((status) => [status, statusLabel(status)])
);
const EMPTY_FILTERS = {
  project: [],
  status: [],
  priority: [],
  label: [],
  withoutLabel: [],
  assignee: undefined,
  q: undefined,
  roots: false,
  parent: undefined,
  subtree: false,
} satisfies Partial<IssuesAcrossParams>;

type Change = (next: Partial<IssuesAcrossParams>) => void;
type RepeatedField = "project" | "status" | "priority" | "label" | "withoutLabel";

function ParentFilter({ address, change }: { address: IssuesAcrossParams; change: Change }) {
  const [key, setKey] = useState(address.parent ?? "");
  const [subtree, setSubtree] = useState(address.subtree);
  const [scopeOpen, setScopeOpen] = useState(false);
  return (
    <form
      aria-label="Parent"
      className="flex min-w-0 flex-wrap items-center gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        change({ parent: key.trim() || undefined, roots: false, subtree });
      }}
    >
      <SearchBox
        label="Parent"
        onChange={setKey}
        placeholder="Issue key"
        size="toolbar"
        value={key}
      />
      <MultiSelect
        emptyMessage="No matching scope."
        label="Parent scope"
        mode="single"
        onOpenChange={setScopeOpen}
        open={scopeOpen}
        options={["Direct children", "Whole subtree"]}
        onPick={(value) => {
          const whole = value === "Whole subtree";
          setSubtree(whole);
          if (address.parent) change({ subtree: whole });
        }}
        searchLabel="Search parent scopes"
        size="toolbar"
        value={subtree ? "Whole subtree" : "Direct children"}
      >
        {subtree ? "Whole subtree" : "Direct children"}
      </MultiSelect>
      <Chip
        onClick={() => change({ parent: key.trim() || undefined, roots: false, subtree })}
        size="toolbar"
      >
        Set parent
      </Chip>
    </form>
  );
}

export function IssuesAcrossControls({
  address,
  change,
  rows,
  visibleProjects,
}: {
  address: IssuesAcrossParams;
  change: Change;
  rows: readonly IssueSummary[];
  visibleProjects: readonly string[] | undefined;
}): ReactNode {
  const [panel, setPanel] = useState<"filter" | "display">();
  const [openField, setOpenField] = useState<RepeatedField | "assignee">();
  const projects = useMemo(
    () => visibleProjects ?? [...new Set(rows.map(({ key }) => issueProject(key)))].sort(),
    [rows, visibleProjects]
  );
  const labels = useMemo(
    () =>
      [
        ...new Set([
          ...rows.flatMap(({ labels }) => labels ?? []),
          ...address.label,
          ...address.withoutLabel,
        ]),
      ].sort(),
    [address.label, address.withoutLabel, rows]
  );
  const people = useMemo(
    () => [
      ...new Set([
        "me",
        "none",
        ...rows.flatMap(({ assignee }) => assignee ?? []),
        ...(address.assignee ? [address.assignee] : []),
      ]),
    ],
    [address.assignee, rows]
  );
  const fields = [
    { field: "project", label: "Project", options: projects },
    {
      field: "status",
      label: "Status",
      options: issueStatuses,
      optionLabel: (value: string) => STATUS_NAMES.get(value) ?? value,
    },
    {
      field: "priority",
      label: "Priority",
      options: PRIORITIES,
      optionLabel: (value: string) => (value === "none" ? "No priority" : `P${value}`),
    },
    { field: "label", label: "Has label", options: labels },
    { field: "withoutLabel", label: "Does not have label", options: labels },
  ] as const;
  const chips: FilterChip[] = fields.flatMap(({ field, label }) =>
    address[field].length === 0
      ? []
      : [
          {
            key: field,
            label: `${label}: ${address[field].join(", ")}`,
            remove: () => change({ [field]: [] }),
          },
        ]
  );
  if (address.assignee)
    chips.push({
      key: "assignee",
      label: `Assignee: ${address.assignee}`,
      remove: () => change({ assignee: undefined }),
    });
  if (address.roots)
    chips.push({ key: "roots", label: "Roots only", remove: () => change({ roots: false }) });
  if (address.parent)
    chips.push({
      key: "parent",
      label: `Parent: ${address.parent} · ${address.subtree ? "Whole subtree" : "Direct children"}`,
      remove: () => change({ parent: undefined, subtree: false }),
    });

  return (
    <ControlRow
      chips={chips}
      clear={chips.length || address.q ? () => change(EMPTY_FILTERS) : undefined}
      display={{
        label: "Group and order",
        onOpenChange: (open) => setPanel(open ? "display" : undefined),
        open: panel === "display",
        sections: [
          {
            id: "group",
            label: "Group by",
            onChange: (value) => {
              const picked = GROUPS.find((option) => option.value === value);
              if (picked) change({ group: picked.value || undefined });
            },
            options: GROUPS,
            value: address.group ?? "",
          },
          {
            id: "order",
            label: "Order by",
            onChange: (value) => {
              const picked = SORTS.find((option) => option.value === value);
              if (picked) change({ sort: picked.value });
            },
            options: SORTS,
            value: address.sort,
          },
        ],
      }}
      search={{
        label: "Search issues",
        placeholder: "Search issues",
        onChange: (value) => change({ q: value || undefined }),
        value: address.q ?? "",
      }}
      size="toolbar"
      switch={{
        label: "Issues view",
        onChange: (value) => {
          const picked = VIEWS.find((option) => option.value === value);
          if (picked) change({ view: picked.value });
        },
        parts: VIEWS,
        value: address.view,
      }}
      trigger={{
        open: panel === "filter",
        onOpenChange: (open) => {
          setPanel(open ? "filter" : undefined);
          setOpenField(undefined);
        },
        children: () => (
          <div className="flex min-w-0 flex-col gap-2">
            {fields.map((definition) => {
              const { field, label, options } = definition;
              const selected =
                field === "status" && address.view === "triage" ? ["triage"] : address[field];
              return (
                <MultiSelect
                  disabled={field === "status" && address.view === "triage"}
                  emptyMessage="No matching options."
                  key={field}
                  label={label}
                  onChange={(values) => change({ [field]: values })}
                  onOpenChange={(open) => setOpenField(open ? field : undefined)}
                  open={openField === field}
                  optionLabel={"optionLabel" in definition ? definition.optionLabel : undefined}
                  options={options}
                  searchLabel={`Search ${label.toLowerCase()}`}
                  selected={selected}
                  size="toolbar"
                  triggerAriaLabel={label}
                >
                  {label}
                </MultiSelect>
              );
            })}
            <MultiSelect
              disabled={address.view === "mine"}
              emptyMessage="No matching assignee."
              label="Assignee"
              mode="single"
              onOpenChange={(open) => setOpenField(open ? "assignee" : undefined)}
              onPick={(value) => change({ assignee: value })}
              open={openField === "assignee"}
              optionLabel={(value) =>
                value === "me" ? "Me" : value === "none" ? "Unassigned" : value
              }
              options={people}
              searchLabel="Search assignees"
              size="toolbar"
              value={address.view === "mine" ? "me" : address.assignee}
            >
              Assignee
            </MultiSelect>
            <Chip
              onClick={() => change({ roots: !address.roots, parent: undefined, subtree: false })}
              selected={address.roots}
              size="toolbar"
            >
              Roots only
            </Chip>
            <ParentFilter
              key={`${address.parent ?? ""}:${address.subtree}`}
              address={address}
              change={change}
            />
          </div>
        ),
      }}
    />
  );
}
