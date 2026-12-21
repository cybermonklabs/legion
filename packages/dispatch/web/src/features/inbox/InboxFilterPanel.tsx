import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { usersQuery } from "../../api/queries";
import {
  FieldFoot,
  FieldRowFace,
  FieldValue,
  fieldRowClass,
  walkFieldList,
} from "../../components/field-list";
import { MultiSelect } from "../../components/MultiSelect";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useLazyPanelFocus } from "../../components/usePanelDismiss";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  buildReferencePath,
  INBOX_ANSWERED_BY,
  INBOX_FILTER_VOCABULARY,
  type InboxAnsweredBy,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { answeredBy, inAnsweredByFilter } from "./done";
import { DONE_WORDS } from "./done-words";
import {
  DIMENSION_LABELS,
  dimensionValue,
  dimensionValueLabel,
  filterCounts,
  type InboxFilters,
  inFieldFilter,
} from "./grouping";
import type { InboxRoute } from "./inbox-route";
import type { InboxListRow } from "./list-row";
import { EVERYONE_FILTER_VALUE, inAssigneeFilter, UNASSIGNED_FILTER_VALUE } from "./sections";

type FilterField = InboxFilterField | "assignee" | "answered-by";

function fieldOptions(
  field: InboxFilterField,
  rows: readonly InboxListRow[],
  viewer: string,
  chosen: readonly string[]
): string[] {
  const vocabulary = INBOX_FILTER_VOCABULARY[field];
  let listed: readonly string[];
  if (vocabulary !== undefined) listed = vocabulary;
  else {
    const keys = new Set<string>();
    for (const row of rows) {
      const value = dimensionValue(row, field, viewer);
      if (value !== NO_FILTER_VALUE) keys.add(value);
    }
    listed = [...keys].sort((left, right) => left.localeCompare(right)).concat(NO_FILTER_VALUE);
  }
  // A value from an address stays reachable even if no row here has it.
  return [...listed, ...chosen.filter((value) => !listed.includes(value))];
}

function assigneeLabel(value: string): string {
  return value === UNASSIGNED_FILTER_VALUE ? "Unassigned" : value;
}

interface InboxFilterPanelProps {
  readonly agent?: { readonly id: string; readonly name: string; readonly remove: () => void };
  readonly answeredByChosen: readonly InboxAnsweredBy[];
  readonly answersCounted: boolean;
  readonly candidates: readonly InboxListRow[];
  readonly changeFilter: (route: InboxRoute) => void;
  readonly clear?: () => void;
  readonly done: boolean;
  readonly filters: InboxFilters;
  readonly route: InboxRoute;
  readonly selection: readonly string[];
  readonly threadsCounted: boolean;
  readonly viewer: string;
}

/** Mounted only while Filter is open, so a closed panel never walks the candidate rows. */
export function InboxFilterPanel({
  agent,
  answeredByChosen,
  answersCounted,
  candidates,
  changeFilter,
  clear,
  done,
  filters,
  route,
  selection,
  threadsCounted,
  viewer,
}: InboxFilterPanelProps): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  useLazyPanelFocus(root);
  const fieldPanel = useNestedPanels<FilterField>(true);
  const assignee = fieldPanel("assignee");
  const [peopleWanted, setPeopleWanted] = useState(false);
  const people = useQuery({ ...usersQuery(), enabled: peopleWanted });
  const matchesOtherFields = (row: InboxListRow, field: FilterField): boolean =>
    INBOX_FILTER_FIELDS.every(
      (other) => other === field || inFieldFilter(row, other, filters[other], viewer)
    ) &&
    (field === "assignee" || inAssigneeFilter(row, selection, viewer)) &&
    (field === "answered-by" || inAnsweredByFilter(row, answeredByChosen));
  const listedPeople = [UNASSIGNED_FILTER_VALUE];
  for (const { login } of people.data ?? []) {
    if (login !== UNASSIGNED_FILTER_VALUE && login !== EVERYONE_FILTER_VALUE)
      listedPeople.push(login);
  }
  const assigneeOptions = [
    ...listedPeople,
    ...selection.filter((value) => !listedPeople.includes(value)),
  ];
  const allCounted = threadsCounted && answersCounted;
  const assigneeCounts = allCounted
    ? filterCounts(candidates, "assignee", (row) => matchesOtherFields(row, "assignee"), viewer)
    : undefined;
  const answeredByCounts = new Map<string, number>();
  if (done && answersCounted) {
    for (const row of candidates) {
      if (row.kind !== "answered" || !matchesOtherFields(row, "answered-by")) continue;
      const by = answeredBy(row.answered);
      if (by !== undefined) answeredByCounts.set(by, (answeredByCounts.get(by) ?? 0) + 1);
    }
  }
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the wrapper only moves focus between field controls.
    <div
      className="flex flex-col"
      onKeyDown={(event) => walkFieldList(event, root.current)}
      ref={root}
    >
      {agent === undefined ? null : (
        <>
          <button
            aria-label="Remove agent filter"
            className={fieldRowClass(false)}
            data-field-row=""
            onClick={() => {
              // The route change removes this button. Hand its focus to the first field now.
              const firstField = root.current?.querySelector<HTMLButtonElement>(
                'button[data-field-row][aria-haspopup="listbox"]'
              );
              firstField?.focus();
              agent.remove();
            }}
            type="button"
          >
            <FieldRowFace label="Agent" mark="×" value={<FieldValue values={[agent.name]} />} />
          </button>
          <Link
            aria-label={`Open live conversation with ${agent.name}`}
            className={fieldRowClass(false)}
            data-field-row=""
            to={buildReferencePath({ kind: "agent-session", session: agent.id })}
          >
            <FieldRowFace
              label=""
              mark="↗"
              value={<span className="text-sm">Live conversation</span>}
            />
          </Link>
        </>
      )}
      {INBOX_FILTER_FIELDS.map((field) => {
        const chosen = filters[field] ?? [];
        const label = DIMENSION_LABELS[field];
        const name = label.toLowerCase();
        const counts = allCounted
          ? filterCounts(candidates, field, (row) => matchesOtherFields(row, field), viewer)
          : undefined;
        return (
          <MultiSelect
            {...fieldPanel(field)}
            emptyMessage={`No matching ${name}.`}
            key={field}
            label={label}
            look="field"
            onChange={(values) => {
              const next = { ...filters };
              if (values.length === 0) delete next[field];
              else next[field] = values;
              changeFilter({
                ...route,
                filters: Object.keys(next).length === 0 ? undefined : next,
              });
            }}
            optionDetail={(value) =>
              counts === undefined ? undefined : String(counts.get(value) ?? 0)
            }
            optionDetailLabel={(value) =>
              counts === undefined ? undefined : `${counts.get(value) ?? 0} rows`
            }
            optionLabel={(value) => dimensionValueLabel(field, value)}
            options={fieldOptions(field, candidates, viewer, chosen)}
            placement="inline"
            searchable={field === "project"}
            searchLabel={`Search ${name}`}
            selected={chosen}
            triggerAriaLabel={`Filter by ${name}`}
          />
        );
      })}
      <MultiSelect
        emptyMessage={people.isPending ? "Loading people…" : "No matching person."}
        error={people.isError ? "Could not load the people list." : null}
        label="Assignee"
        look="field"
        onChange={(assignees) => changeFilter({ ...route, assignees })}
        onOpenChange={(open) => {
          if (open) setPeopleWanted(true);
          assignee.onOpenChange(open);
        }}
        onRetry={() => void people.refetch()}
        open={assignee.open}
        optionDetail={(value) =>
          assigneeCounts === undefined
            ? value === viewer
              ? "you"
              : undefined
            : `${value === viewer ? "you · " : ""}${assigneeCounts.get(value) ?? 0}`
        }
        optionDetailLabel={(value) =>
          assigneeCounts === undefined
            ? undefined
            : `${value === viewer ? "you, " : ""}${assigneeCounts.get(value) ?? 0} rows`
        }
        optionLabel={assigneeLabel}
        options={assigneeOptions}
        placement="inline"
        searchLabel="Search people"
        selected={selection}
        triggerAriaLabel="Filter by assignee"
      >
        <FieldValue
          empty="Everyone"
          values={selection.map((value) => (value === viewer ? "You" : assigneeLabel(value)))}
        />
      </MultiSelect>
      {done ? (
        <MultiSelect
          {...fieldPanel("answered-by")}
          emptyMessage="No matching choice."
          label={DONE_WORDS.answeredBy.label}
          look="field"
          onChange={(values) => {
            const chosen = INBOX_ANSWERED_BY.filter((value) => values.includes(value));
            changeFilter({ ...route, answeredBy: chosen.length === 0 ? undefined : chosen });
          }}
          optionDetail={(value) =>
            answersCounted ? String(answeredByCounts.get(value) ?? 0) : undefined
          }
          optionDetailLabel={(value) =>
            answersCounted ? `${answeredByCounts.get(value) ?? 0} rows` : undefined
          }
          optionLabel={(value) =>
            value === "agent" ? DONE_WORDS.answeredBy.agent : DONE_WORDS.answeredBy.you
          }
          options={[...INBOX_ANSWERED_BY]}
          placement="inline"
          searchable={false}
          searchLabel="Search choices"
          selected={answeredByChosen}
          triggerAriaLabel="Filter by answered by"
        />
      ) : null}
      {clear === undefined ? null : <FieldFoot onPress={clear}>Clear filters</FieldFoot>}
    </div>
  );
}
