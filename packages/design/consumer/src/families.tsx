import { AttentionBadge } from "@legion/design/components/Badge";
import { Button } from "@legion/design/components/Button";
import { CappedGroup } from "@legion/design/components/CappedGroup";
import { CardHeader } from "@legion/design/components/CardHeader";
import { Checkbox } from "@legion/design/components/Checkbox";
import { Chip } from "@legion/design/components/Chip";
import { ConfirmDialog } from "@legion/design/components/ConfirmDialog";
import {
  DataTable,
  DataTableCells,
  DataTableGroupRow,
  type DataTableNames,
  type RowNoun,
  useDataTable,
} from "@legion/design/components/DataTable";
import { Dialog, DialogPopup, DialogTitle } from "@legion/design/components/Dialog";
import { EmptyState } from "@legion/design/components/EmptyState";
import { Field } from "@legion/design/components/Field";
import { Link } from "@legion/design/components/forms/Link";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { Pager } from "@legion/design/components/Pager";
import { RefusableButton } from "@legion/design/components/RefusableButton";
import { Row, RowActionFragment, RowFragment, RowGrid } from "@legion/design/components/Row";
import { SearchBox } from "@legion/design/components/SearchBox";
import { SegmentedControl } from "@legion/design/components/SegmentedControl";
import { SelectionBar } from "@legion/design/components/SelectionBar";
import { TooltipsProvider } from "@legion/design/components/surface";
import { Tabs } from "@legion/design/components/Tabs";
import { Tooltip } from "@legion/design/components/Tooltip";
import { useTableLayout } from "@legion/design/components/table-layout";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import * as palette from "@legion/design/theme/palette";
import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { type ComponentType, type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

type Sample = { id: string; name: string; category: string };
const samples: Sample[] = [
  { id: "beta", name: "Beta", category: "Blue" },
  { id: "alpha", name: "Alpha", category: "Red" },
  { id: "gamma", name: "Gamma", category: "Red" },
];
const alphabetical = [samples[1], samples[0], samples[2]];
const columns: ColumnDef<Sample>[] = [
  {
    accessorKey: "name",
    header: "Name",
    sortDescFirst: false,
    enableColumnFilter: false,
    size: 240,
  },
];
const layoutColumns = { ids: ["name"], rowAttribute: "data-sample-row" };
const noun: RowNoun = {
  one: "sample",
  many: "samples",
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
};
const noCounts = new Map<string, number>();

function useSamples(key: string, rows: Sample[], pageSize: number) {
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<GroupingState>([]);
  const [columnFilters, setColumnFilters] = useState<ColumnFiltersState>([]);
  const [globalFilter, setGlobalFilter] = useState("");
  const [pagination, setPagination] = useState<PaginationState>({ pageIndex: 0, pageSize });
  const layout = useTableLayout(key, layoutColumns);
  const names: DataTableNames = {
    rowAttribute: "data-sample-row",
    groupAttribute: "data-sample-group",
    linkAttribute: "data-sample-link",
    keymap: {
      scope: "global",
      next: { id: `${key}-next`, keys: "j", label: "Next sample" },
      previous: { id: `${key}-previous`, keys: "k", label: "Previous sample" },
      open: { id: `${key}-open`, keys: "o", label: "Open sample" },
      openOnEnter: { id: `${key}-enter`, keys: "Enter", label: "Open focused sample" },
    },
  };
  const state = { sorting, grouping, columnFilters, globalFilter, pagination };
  return useDataTable({
    rows,
    columns,
    getRowId: (row) => row.id,
    layout,
    names,
    state,
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setColumnFilters,
    onGlobalFilterChange: setGlobalFilter,
    onPaginationChange: setPagination,
    viewKey: JSON.stringify(state),
  });
}

function SampleTable() {
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState<string[]>([]);
  const [open, setOpen] = useState(false);
  const rows = samples.filter(
    (row) =>
      row.name.toLowerCase().includes(query.toLowerCase()) &&
      (selected.length === 0 || selected.includes(row.category))
  );
  const model = useSamples("consumer-table", rows, 3);
  return (
    <div className="min-w-0 space-y-3">
      <SearchBox label="Table search" value={query} onChange={setQuery} />
      <MultiSelect
        label="Table category"
        searchLabel="Find table categories"
        emptyMessage="No categories"
        options={["Blue", "Red"]}
        selected={selected}
        onChange={setSelected}
        open={open}
        onOpenChange={setOpen}
      />
      <DataTable
        model={model}
        label="Samples"
        scrollTestId="samples-scroll"
        empty="No samples match."
        openFilter={undefined}
        onOpenFilterChange={() => undefined}
        filterCounts={noCounts}
        noun={noun}
        fitRows
        pager={{ pageSizes: [2, 3], testId: "table-pager" }}
        renderRow={({ row, index, measure }) => (
          <tr key={row.id} data-sample-row={row.id} data-index={index} ref={measure} tabIndex={-1}>
            <DataTableCells row={row} />
          </tr>
        )}
        renderGroup={({ entry, index, measure }) => (
          <DataTableGroupRow
            columns={1}
            expanded={entry.row.getIsExpanded()}
            heading="Samples"
            index={index}
            label="Toggle samples"
            measure={measure}
            onToggle={entry.row.getToggleExpandedHandler()}
            width={240}
          />
        )}
      />
    </div>
  );
}
function SamplePager() {
  const model = useSamples("consumer-pager", alphabetical, 2);
  return (
    <>
      <p role="status">
        {model.table
          .getRowModel()
          .rows.map((row) => row.original.name)
          .join(", ")}
      </p>
      <Pager table={model.table} noun={noun} pageSizes={[2, 3]} testId="sample-pager" />
    </>
  );
}
function SampleTabs() {
  const [tab, setTab] = useState("overview");
  return (
    <>
      <Tabs
        activeTab={tab}
        ariaLabel="Sample sections"
        idPrefix="samples"
        tabs={[
          { id: "overview", label: "Overview" },
          { id: "history", label: "History" },
        ]}
        onSelect={setTab}
      />
      <div role="tabpanel" id={`samples-${tab}-panel`} aria-labelledby={`samples-${tab}-tab`}>
        {tab === "history" ? "Past samples" : "Current samples"}
      </div>
    </>
  );
}
function Results({ rows }: { rows: readonly Sample[] }) {
  return (
    <ul aria-label="Results">
      {rows.map((row) => (
        <li key={row.id}>{row.name}</li>
      ))}
    </ul>
  );
}
function SampleSearch() {
  const [query, setQuery] = useState("");
  return (
    <>
      <SearchBox label="Search samples" value={query} onChange={setQuery} />
      <Results
        rows={samples.filter((row) => row.name.toLowerCase().includes(query.toLowerCase()))}
      />
    </>
  );
}
function SampleFilters() {
  const [selected, setSelected] = useState<string[]>([]);
  const [open, setOpen] = useState(false);
  return (
    <>
      <MultiSelect
        label="Category"
        searchLabel="Find categories"
        emptyMessage="No categories"
        options={["Blue", "Red"]}
        selected={selected}
        onChange={setSelected}
        open={open}
        onOpenChange={setOpen}
      />
      <Results
        rows={samples.filter((row) => selected.length === 0 || selected.includes(row.category))}
      />
    </>
  );
}
function SampleSegmented() {
  const [density, setDensity] = useState("Comfortable");
  return (
    <>
      <SegmentedControl
        label="Sample density"
        parts={[
          { label: "Comfortable", value: "Comfortable" },
          { label: "Compact", value: "Compact" },
        ]}
        value={density}
        onChange={setDensity}
      />
      <p role="status">{density} samples</p>
    </>
  );
}
function SampleChips() {
  const [blue, setBlue] = useState(true);
  return (
    <>
      <CappedGroup name="sample-filters" label="Sample filters">
        {blue ? (
          <Chip selected removable aria-label="Remove Blue filter" onClick={() => setBlue(false)}>
            Blue
          </Chip>
        ) : null}
      </CappedGroup>
      <p role="status">{blue ? "Blue filter" : "No filters"}</p>
    </>
  );
}
function SampleBadges() {
  const [count, setCount] = useState(3);
  return (
    <>
      <span role="status" aria-label="Attention count">
        <AttentionBadge count={count} />
      </span>
      <button type="button" onClick={() => setCount((value) => Math.max(0, value - 1))}>
        Resolve one
      </button>
    </>
  );
}
function SampleButtons() {
  const [runs, setRuns] = useState(0);
  return (
    <>
      <RefusableButton refusal={null} onPress={() => setRuns((value) => value + 1)}>
        Run sample
      </RefusableButton>
      <RefusableButton refusal="No sample is selected.">Unavailable action</RefusableButton>
      <p role="status">
        Ran {runs} sample{runs === 1 ? "" : "s"}
      </p>
    </>
  );
}
function SampleSelection() {
  const [rows, setRows] = useState(alphabetical);
  const [selected, setSelected] = useState<string[]>([]);
  const list = useRef<HTMLUListElement>(null);
  return (
    <>
      <ul ref={list}>
        {rows.map((row) => (
          <li key={row.id} data-selected={selected.includes(row.id) ? "true" : undefined}>
            <label>
              <input
                type="checkbox"
                checked={selected.includes(row.id)}
                onChange={(event) =>
                  setSelected((ids) =>
                    event.target.checked ? [...ids, row.id] : ids.filter((id) => id !== row.id)
                  )
                }
              />
              Select {row.name}
            </label>
          </li>
        ))}
      </ul>
      <SelectionBar
        count={selected.length}
        label="Selected samples"
        marked={() => [...(list.current?.querySelectorAll('[data-selected="true"]') ?? [])]}
      >
        <button
          type="button"
          onClick={() => {
            setRows((current) => current.filter((row) => !selected.includes(row.id)));
            setSelected([]);
          }}
        >
          Archive selected
        </button>
      </SelectionBar>
    </>
  );
}
function SampleEmpty() {
  const [empty, setEmpty] = useState(true);
  return empty ? (
    <EmptyState
      label="No samples"
      message="No samples match."
      action={
        <button type="button" onClick={() => setEmpty(false)}>
          Reset filters
        </button>
      }
    />
  ) : (
    <Results rows={[samples[1]]} />
  );
}
function SampleDialogs() {
  const [open, setOpen] = useState(false);
  const [runs, setRuns] = useState(0);
  const [settings, setSettings] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Open confirmation
      </button>
      <p role="status">Confirmed {runs} samples</p>
      {open ? (
        <ConfirmDialog
          title="Run sample?"
          body="Run the synthetic sample."
          confirmLabel="Confirm run"
          onCancel={() => setOpen(false)}
          onConfirm={() => {
            setRuns((value) => value + 1);
            setOpen(false);
          }}
        />
      ) : null}
      <button type="button" onClick={() => setSettings(true)}>
        Open settings sample
      </button>
      <Dialog open={settings} onOpenChange={setSettings}>
        <DialogPopup aria-label="Sample settings">
          <DialogTitle>Sample settings</DialogTitle>
          <button type="button">First setting</button>
          <details>
            <summary>More settings</summary>
            <p>Additional sample settings.</p>
          </details>
          <button type="button" disabled>
            Unavailable setting
          </button>
          <button type="button" tabIndex={-1}>
            Pointer-only setting
          </button>
          <details>
            <summary tabIndex={-1}>Pointer-only disclosure</summary>
            <p>Additional pointer-only settings.</p>
          </details>
        </DialogPopup>
      </Dialog>
    </>
  );
}
function SampleCompoundRow({ tooltips }: { tooltips: boolean }) {
  const [version, setVersion] = useState("2");
  const [versionsOpen, setVersionsOpen] = useState(false);
  const [reviewsOpen, setReviewsOpen] = useState(false);
  const [diff, setDiff] = useState(false);
  const approval = useRef<HTMLButtonElement>(null);
  const stale = version === "2";
  const facts = `Approved version 1; current version ${version}`;
  return (
    <TooltipsProvider enabled={tooltips}>
      <Row data-testid={tooltips ? "compound-row" : "compound-row-suppressed"}>
        <RowGrid composition="fragments">
          <RowFragment id="identity" place="words">
            <span>{tooltips ? "Sample document" : "Tooltip-free sample document"}</span>
          </RowFragment>
          <RowActionFragment
            id="copy"
            action={{
              kind: "copy",
              id: "copy-document",
              what: "sample document",
              value: "sample/document",
              text: "Copy",
            }}
          />
          <RowFragment id="approval" place="actions">
            <Tooltip keepTrigger content={stale ? facts : undefined}>
              <Button ref={approval} onPress={() => setReviewsOpen(true)}>
                Approved v1
              </Button>
            </Tooltip>
          </RowFragment>
          <RowFragment id="connection" place="status">
            <span>Connected</span>
          </RowFragment>
          <RowFragment id="activity" place="attribution">
            <span data-consumer-row-activity="">9 December 2026</span>
          </RowFragment>
          <RowFragment id="saved" place="status">
            <span>Saved</span>
          </RowFragment>
          <RowFragment id="document-controls" place="actions">
            <MultiSelect
              mode="single"
              label="Sample version"
              searchLabel="Search sample versions"
              emptyMessage="No sample version matches."
              open={versionsOpen}
              onOpenChange={setVersionsOpen}
              options={["1", "2"]}
              optionLabel={(value) => `Version ${value}`}
              value={version}
              onPick={setVersion}
            >
              Version {version}
            </MultiSelect>
            <Button aria-pressed={diff} onPress={() => setDiff((value) => !value)}>
              Diff
            </Button>
          </RowFragment>
          {tooltips ? null : (
            <RowFragment id="facts" place="context">
              <span data-consumer-approval-facts="">{facts}</span>
            </RowFragment>
          )}
        </RowGrid>
      </Row>
      <Dialog
        open={reviewsOpen}
        onOpenChange={setReviewsOpen}
        restoreFocusTo={() => approval.current}
      >
        <DialogPopup aria-label="Sample reviews">
          <DialogTitle>Sample reviews</DialogTitle>
          <p>Approved version 1</p>
          <Button onPress={() => setReviewsOpen(false)}>Close sample reviews</Button>
        </DialogPopup>
      </Dialog>
    </TooltipsProvider>
  );
}

function SampleRows() {
  const [selected, setSelected] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [pinned, setPinned] = useState(false);
  const [copyTitle, setCopyTitle] = useState(true);
  return (
    <>
      <Row
        data-testid="default-row"
        title="Default item row"
        mark={{ bullet: true }}
        status={{ state: pinned ? "saving" : "idle" }}
        time={{
          relative: "2 d",
          full: "9 December 2026, 10:00 UTC",
          dateTime: "2026-12-09T10:00:00Z",
        }}
        actions={[
          {
            kind: "button",
            id: "edit-default",
            label: "Edit default",
            onPress: () => setExpanded(true),
          },
        ]}
      />
      <Row data-testid="fragment-row" selected={selected}>
        <RowGrid composition="fragments">
          <RowFragment id="selection" place="fold">
            <Checkbox
              label="Select sample agent"
              checked={selected}
              onCheckedChange={setSelected}
            />
          </RowFragment>
          <RowFragment id="identity" place="words">
            <Button aria-expanded={expanded} onPress={() => setExpanded((value) => !value)}>
              Sample agent
            </Button>
            <Link href="/sample/live">Live sample</Link>
          </RowFragment>
          <RowActionFragment
            id="copy-id"
            action={{
              kind: "copy",
              id: "copy-id",
              what: "sample ID",
              value: "sample-123",
              text: "ID",
            }}
          />
          {copyTitle && (
            <RowActionFragment
              id="copy-title"
              action={{
                kind: "copy",
                id: "copy-title",
                what: "sample title",
                value: "Sample agent",
                text: "title",
              }}
            />
          )}
          <RowFragment id="environment" place="context">
            <span>
              <Link href="/sample/machine">Sample machine</Link> · /workspaces/sample
            </span>
            <CappedGroup
              name="sample-roles"
              label="sample roles"
              className="flex flex-wrap items-center gap-2"
            >
              {[
                "reviewer",
                "builder",
                "writer",
                "planner",
                "tester",
                "reader",
                "keeper",
                "runner",
                "owner",
                "helper",
                "observer",
              ].map((role) => (
                <span key={role}>{role}</span>
              ))}
            </CappedGroup>
          </RowFragment>
          <RowFragment id="liveness" place="status">
            <span>Unresponsive</span>
          </RowFragment>
          <RowFragment id="activity" place="attribution">
            <span data-consumer-row-activity="">No activity</span>
          </RowFragment>
          <RowFragment id="counts" place="status">
            <Button onPress={() => setExpanded(true)}>Unread 2</Button>
            <Link href="/sample/needs-you">Needs you 1</Link>
            <Link href="/sample/waiting">Waiting on agent 1</Link>
          </RowFragment>
          <RowActionFragment
            id="pin"
            action={{
              kind: "button",
              id: "pin",
              label: pinned ? "Unpin sample" : "Pin sample",
              iconOnly: true,
              glyph: "M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z",
              pressed: pinned,
              onPress: () => setPinned((value) => !value),
            }}
          />
        </RowGrid>
        <div hidden={!expanded}>
          <Field label="Sample draft" />
        </div>
      </Row>
      <Button onPress={() => setCopyTitle((value) => !value)}>Toggle title copy</Button>
      <SampleCompoundRow tooltips />
      <SampleCompoundRow tooltips={false} />
    </>
  );
}

function SampleHeaders() {
  const [outcome, setOutcome] = useState<"Waiting" | "Kept" | "Discarded">("Waiting");
  return (
    <CardHeader
      data-testid="conditional-header"
      issue={{ kind: "item", title: "Sample decision", href: "#sample-decision" }}
      urgency={{ level: 1 }}
      kind={{ kind: "decision", word: "Decision" }}
      who={{ author: { kind: "agent", name: "Sample reviewer" }, avatar: false }}
      time={{
        relative: "now",
        full: "13 December 2026, 12:00 UTC",
        dateTime: "2026-12-13T12:00:00Z",
      }}
      status={{ record: { word: outcome } }}
      actions={
        outcome !== "Waiting"
          ? []
          : [
              { kind: "button", id: "keep", label: "Keep", onPress: () => setOutcome("Kept") },
              {
                kind: "button",
                id: "discard",
                label: "Discard",
                onPress: () => setOutcome("Discarded"),
              },
            ]
      }
    />
  );
}

function Providers({ children }: { children: ReactNode }) {
  return (
    <MemoryRouter>
      <KeymapProvider>{children}</KeymapProvider>
    </MemoryRouter>
  );
}
function family(Component: ComponentType): ComponentType {
  return function Family() {
    return (
      <Providers>
        <Component />
      </Providers>
    );
  };
}
const contents = {
  tables: SampleTable,
  pager: SamplePager,
  tabs: SampleTabs,
  search: SampleSearch,
  filters: SampleFilters,
  segmented: SampleSegmented,
  chips: SampleChips,
  badges: SampleBadges,
  buttons: SampleButtons,
  selection: SampleSelection,
  empty: SampleEmpty,
  dialogs: SampleDialogs,
  rows: SampleRows,
  headers: SampleHeaders,
};
export const families = {
  tables: family(SampleTable),
  pager: family(SamplePager),
  tabs: family(SampleTabs),
  search: family(SampleSearch),
  filters: family(SampleFilters),
  segmented: family(SampleSegmented),
  chips: family(SampleChips),
  badges: family(SampleBadges),
  buttons: family(SampleButtons),
  selection: family(SampleSelection),
  empty: family(SampleEmpty),
  dialogs: family(SampleDialogs),
  rows: family(SampleRows),
  headers: family(SampleHeaders),
};
export function Showcase() {
  return (
    <Providers>
      <main
        data-consumer
        data-testid="main-content"
        className="mx-auto min-w-0 max-w-5xl space-y-6 p-4"
      >
        <h1 className="text-xl font-semibold">Design consumer</h1>
        {Object.entries(contents).map(([name, Component]) => (
          <section key={name} aria-label={`${name} family`} className="min-w-0 space-y-3">
            <h2 className="text-lg font-semibold">{name}</h2>
            <Component />
          </section>
        ))}
        <section aria-label="Shared palette" className="min-w-0 space-y-3">
          <h2 className="text-lg font-semibold">palette</h2>
          {/* The swatch names, read from the palette entry at run time and shown as text: the
              page draws no colour of its own, only the controls' recipes. */}
          <ul aria-label="Swatch names" className="flex flex-wrap gap-x-3 gap-y-1">
            {Object.values(palette).map((swatch) => (
              <li key={swatch.name}>{swatch.name}</li>
            ))}
          </ul>
        </section>
      </main>
    </Providers>
  );
}
