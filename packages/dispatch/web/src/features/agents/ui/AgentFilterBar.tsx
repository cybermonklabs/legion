import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { type ReactNode, type RefObject, useState } from "react";

import type { Agent } from "../../../api/types";
import type { MenuField } from "../../../components/field-menu";
import { ControlRow } from "../../../components/list/ControlRow";
import { commaListText } from "../../../lib/page-address";
import { AGENT_GROUPS, GROUP_FILTER_LABELS } from "../agent-groups";
import {
  AGENT_GROUPING_LABELS,
  AGENT_GROUPINGS,
  type AgentFilters,
  filterOptions,
} from "../agent-search";

/** The two lists whose picks can take the address past what it keeps: a machine's name and a
 *  role are any length, while the four groups are short words of the page's own. */
type BoundedFilter = "machine" | "role";

/**
 * The control bar the page's controls sit in (`ControlRow`), handed each control as its props:
 * the search box, **Filter** over the three narrowings that are no column of a table here -
 * group, machine and role, one row each whose choices hold a text box that narrows them - and
 * **View**, which picks what the list is grouped by. The page has no **Clear filters**: each row
 * clears its own. A pick that would take the machine or the role list past what the address keeps
 * is refused, in words under that list (`boundedField`).
 *
 * Use the short placeholder `Search agents` so it stays legible in the phone bar.
 */
export function AgentFilterBar({
  agents,
  filters,
  onFilters,
  searchInputRef,
}: {
  agents: readonly Agent[];
  filters: AgentFilters;
  /** Writes the fields it is handed and no other (`useAgentFilters`). */
  onFilters: (changed: Partial<AgentFilters>) => void;
  searchInputRef: RefObject<HTMLInputElement | null>;
}): ReactNode {
  const { machines, roles } = filterOptions(agents);
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  /** The page's refusal of the reader's last pick in the machine or the role list, in words, and
   *  the list it was in; null while it refused none. */
  const [refusal, setRefusal] = useState<{ list: BoundedFilter; words: string } | null>(null);
  const write = (changed: Partial<AgentFilters>) => {
    setRefusal(null);
    onFilters(changed);
  };
  /** The machine or the role row. The address writes a list whole (`commaListParam`), so a pick
   *  that would take the list's text there (`commaListText`) past `SEARCH_QUERY_MAX` characters is
   *  refused, in words under the list, and the address keeps the list it had; any other change is
   *  written. The refusal goes with the next change written, a search typed in the list, or the
   *  Filter panel opened again. */
  const boundedField = (
    list: BoundedFilter,
    label: string,
    options: readonly string[],
    current: readonly string[]
  ): MenuField => ({
    emptyMessage: `No ${list} matches that.`,
    error: refusal?.list === list ? refusal.words : null,
    id: list,
    kind: "many",
    label,
    name: `Filter by ${list}`,
    onChange: (next) => {
      const length = commaListText(next).length;
      if (next.length > current.length && length > SEARCH_QUERY_MAX) {
        const count = (value: number) => value.toLocaleString("en-US");
        setRefusal({
          list,
          words: `Not added: the address keeps at most ${count(SEARCH_QUERY_MAX)} characters of ${list}s, and this pick would make ${count(length)}.`,
        });
        return;
      }
      write(list === "machine" ? { machines: [...next] } : { roles: [...next] });
    },
    onQueryChange: () => setRefusal(null),
    options,
    searchLabel: `Search ${list}s`,
    selected: current,
  });
  const fields = (): MenuField[] => [
    {
      emptyMessage: "No group matches that.",
      id: "group",
      kind: "many",
      label: "Group",
      name: "Filter by group",
      onChange: (next) => write({ groups: AGENT_GROUPS.filter((group) => next.includes(group)) }),
      optionLabel: (value) => GROUP_FILTER_LABELS.get(value) ?? value,
      options: AGENT_GROUPS,
      searchLabel: "Search groups",
      selected: filters.groups,
    },
    boundedField("machine", "Machine", machines, filters.machines),
    boundedField("role", "Role", roles, filters.roles),
  ];
  return (
    <ControlRow
      className="mb-3"
      display={{
        label: "View",
        layout: "fields",
        onOpenChange: setViewOpen,
        open: viewOpen,
        sections: [
          {
            id: "group",
            label: "Group by",
            onChange: (next) =>
              write({ grouping: AGENT_GROUPINGS.find((grouping) => grouping === next) }),
            options: AGENT_GROUPINGS.map((grouping) => ({
              label: AGENT_GROUPING_LABELS[grouping],
              value: grouping,
            })),
            value: filters.grouping,
          },
        ],
      }}
      filter={{
        count: filters.groups.length + filters.machines.length + filters.roles.length,
        fields,
        onOpenChange: (open) => {
          if (open) setRefusal(null);
          setFilterOpen(open);
        },
        open: filterOpen,
      }}
      keyScope="agents"
      search={{
        "data-testid": "agents-filter-search",
        label: "Search agents",
        onChange: (value) => write({ search: value }),
        placeholder: "Search agents",
        ref: searchInputRef,
        value: filters.search,
      }}
    />
  );
}
