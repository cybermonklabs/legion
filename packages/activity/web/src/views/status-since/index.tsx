import {
  Badge,
  Button,
  Dialog,
  DialogClose,
  DialogPopup,
  DialogTitle,
  DialogTrigger,
  Popover,
  PopoverPopup,
  PopoverTrigger,
  Tab,
  TabList,
  TabPanel,
  Tabs,
} from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import { type FormEvent, useState } from "react";
import type {
  FiledIssue,
  PullRecord,
  StatusChange,
  StatusRecord,
  StatusSinceResponse,
} from "../../../../server/views/status-since";
import { RecordLink, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";
import {
  ActivityTable,
  dateTime,
  dispatchHref,
  Figures,
  pullHref,
  RecordTime,
  sourceLink,
  titleCase,
  useActivityView,
  ViewState,
} from "./presentation";

interface ChangeRow extends StatusChange {
  title: string;
  sameDay: boolean;
}
const changes: ColumnDef<ChangeRow>[] = [
  {
    id: "issue",
    accessorFn: (r) => `${r.issue} ${r.title}`,
    header: "Issue",
    cell: ({ row: { original: r } }) => (
      <RecordLink
        issue={r.issue}
        external={r.link.startsWith("dispatch://") ? dispatchHref(r.issue) : r.link}
        ask
      >
        <span className="block line-clamp-2">{r.title || r.issue}</span>
        {r.title && <small className="block text-xs text-text-muted">{r.issue}</small>}
      </RecordLink>
    ),
  },
  {
    id: "state",
    accessorFn: (r) => `${titleCase(r.from)} → ${titleCase(r.to)}`,
    header: "Change",
    cell: ({ row: { original: r } }) => (
      <span className="flex flex-col gap-x-1 sm:flex-row">
        <span>{titleCase(r.from)}</span>
        <span className="whitespace-nowrap">→ {titleCase(r.to)}</span>
      </span>
    ),
  },
  {
    accessorKey: "time",
    header: "UTC",
    enableGlobalFilter: false,
    cell: ({ row }) => <RecordTime at={row.original.time} compact={row.original.sameDay} />,
  },
];

const filedColumns: ColumnDef<FiledIssue>[] = [
  {
    id: "issue",
    header: "Issue",
    accessorFn: (row) => `${row.issue} ${row.title}`,
    cell: ({ row: { original: r } }) => (
      <RecordLink
        issue={r.issue}
        external={r.link.startsWith("dispatch://") ? dispatchHref(r.issue) : r.link}
        ask
      >
        <span className="block">{r.title || r.issue}</span>
        {r.title && <small className="block text-xs text-text-muted">{r.issue}</small>}
      </RecordLink>
    ),
  },
  { id: "status", header: "First state", accessorFn: (row) => titleCase(row.status) },
  {
    accessorKey: "time",
    header: "UTC",
    enableGlobalFilter: false,
    cell: ({ row }) => <RecordTime at={row.original.time} />,
  },
];

function QuotedRecord({ record, ask }: { record: StatusRecord; ask: boolean }) {
  const href = dispatchHref(record.issue_key, ask ? "ask" : "comment", record.id);
  return (
    <>
      <Dialog>
        <DialogTrigger
          render={
            <button type="button" className={`${sourceLink} block max-w-lg py-1 text-left`} />
          }
        >
          <span className="line-clamp-2 whitespace-normal">{record.label}</span>
        </DialogTrigger>
        <DialogPopup className="flex max-h-[80dvh] flex-col gap-3">
          <DialogTitle>{ask ? "Open ask" : "Status comment"}</DialogTitle>
          <p className="text-xs text-text-muted">
            <RecordTime at={record.at} /> UTC · {record.issue_key}
          </p>
          <blockquote className="overflow-auto border-l-2 border-border-strong pl-3 text-sm whitespace-pre-wrap break-words">
            {record.label}
          </blockquote>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <a href={href} className={sourceLink}>
              Open in Dispatch
            </a>
            <DialogClose render={<Button variant="secondary">Close</Button>} />
          </div>
        </DialogPopup>
      </Dialog>
      <a
        href={href}
        className={`${sourceLink} text-xs`}
        aria-label={`${ask ? "Ask" : "Status comment"} on ${record.issue_key} in Dispatch`}
      >
        Source
      </a>
    </>
  );
}

function quotedColumns(ask: boolean): ColumnDef<StatusRecord>[] {
  return [
    {
      accessorKey: "issue_key",
      header: "Issue",
      cell: ({ row }) => (
        <RecordLink issue={row.original.issue_key} external={dispatchHref(row.original.issue_key)}>
          {row.original.issue_key}
        </RecordLink>
      ),
    },
    {
      accessorKey: "label",
      header: ask ? "Question" : "Quote",
      cell: ({ row }) => <QuotedRecord record={row.original} ask={ask} />,
    },
    {
      accessorKey: "at",
      header: ask ? "Asked" : "Updated",
      enableGlobalFilter: false,
      cell: ({ row }) => <RecordTime at={row.original.at} />,
    },
  ];
}

const askColumns = quotedColumns(true);
const commentColumns = quotedColumns(false);

function pullColumns(merged: boolean): ColumnDef<PullRecord>[] {
  return [
    {
      id: "title",
      accessorFn: (p) => `${p.title} ${p.repo} #${p.number}`,
      header: "Pull request",
      cell: ({ row: { original: p } }) => (
        <RecordLink
          issue={p.current_issue || p.merged_issue || undefined}
          pull={p}
          external={pullHref(p)}
          ask
        >
          <span className="block line-clamp-2">{p.title || "Pull request"}</span>
          <small className="block text-xs text-text-muted">#{p.number}</small>
        </RecordLink>
      ),
    },
    {
      accessorKey: merged ? "merged_issue" : "current_issue",
      header: "Credit",
      cell: ({ row: { original: p } }) => {
        const issue = merged ? p.merged_issue : p.current_issue;
        return issue ? (
          <RecordLink issue={issue} external={dispatchHref(issue)}>
            {issue}
          </RecordLink>
        ) : (
          "—"
        );
      },
    },
    merged
      ? {
          accessorKey: "merged_at_ms",
          header: "Merged",
          enableGlobalFilter: false,
          cell: ({ row }) =>
            row.original.merged_at_ms && <RecordTime at={row.original.merged_at_ms} />,
        }
      : {
          id: "state",
          accessorFn: (p) => (p.state === "open" && p.draft ? "Draft" : titleCase(p.state)),
          header: "GitHub",
          cell: ({ getValue }) => <Badge>{String(getValue())}</Badge>,
        },
  ];
}

const openColumns = pullColumns(false);
const openedColumns: ColumnDef<PullRecord>[] = [
  ...openColumns,
  {
    accessorKey: "opened_at_ms",
    header: "Opened",
    enableGlobalFilter: false,
    cell: ({ row }) =>
      row.original.opened_at_ms !== null && <RecordTime at={row.original.opened_at_ms} />,
  },
];
const mergedColumns = pullColumns(true);

function SincePicker({
  since,
  current,
  onChange,
}: {
  since: number | null;
  current: string | undefined;
  onChange: (value?: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [choice, setChoice] = useState("");
  function submit(event: FormEvent) {
    event.preventDefault();
    if (!choice) return;
    onChange(new Date(`${choice}Z`).toISOString());
    setOpen(false);
  }
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (next) setChoice(since === null ? "" : new Date(since).toISOString().slice(0, 16));
        setOpen(next);
      }}
    >
      <PopoverTrigger
        render={
          <Button variant="secondary">
            {since === null ? "Choose start" : `Since ${dateTime.format(since)} UTC`}
          </Button>
        }
      />
      <PopoverPopup>
        <form onSubmit={submit} className="flex flex-col gap-3">
          <label className="flex flex-col gap-1 text-xs font-medium text-text-muted">
            Start in UTC
            <input
              className="min-h-10 rounded-md border border-border-strong bg-bg px-2 text-sm text-text"
              type="datetime-local"
              required
              max={new Date().toISOString().slice(0, 16)}
              value={choice}
              onChange={(event) => setChoice(event.currentTarget.value)}
            />
          </label>
          <div className="flex flex-wrap gap-2">
            <Button type="submit">Apply</Button>
            {current && (
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  onChange();
                  setOpen(false);
                }}
              >
                Use last comment
              </Button>
            )}
          </div>
        </form>
      </PopoverPopup>
    </Popover>
  );
}

export function StatusSinceView(props: ViewProps) {
  const [since, setSince] = useState<string>();
  const query = useActivityView<StatusSinceResponse>("status-since", props, since ? { since } : {});
  const data = query.data;
  const titles = new Map(props.tree.nodes.map(({ key, title }) => [key, title]));
  const changedIssues = new Set(data?.changes.map((r) => r.issue));
  return (
    <section
      className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto sm:gap-4"
      aria-labelledby="status-since-heading"
    >
      <ViewHeading
        id="status-since-heading"
        question="What changed since check-in?"
        readAt={data?.readAt}
      />
      <SincePicker since={data?.since ?? null} current={since} onChange={setSince} />
      {data ? (
        <>
          <Figures
            items={[
              { value: data.since === null ? "—" : data.merged.length, label: "Merged" },
              { value: data.since === null ? "—" : changedIssues.size, label: "Issues changed" },
              { value: data.asks.length, label: "Open asks" },
              {
                value:
                  data.open.length + data.opened.filter((pull) => pull.state === "open").length,
                label: "Open pull requests",
              },
            ]}
          />
          {data.since === null && (
            <p className="text-sm text-text-muted">
              No comment sets the start. Choose one to see merges and changes.
            </p>
          )}
          {data.unknown.length > 0 && (
            <p className="text-sm text-text-muted">
              GitHub has no recorded state for some credited pull requests.
            </p>
          )}
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
            {data.checkpoint && (
              <a
                className={`${sourceLink} text-xs`}
                href={dispatchHref(data.checkpoint.issue_key, "comment", data.checkpoint.id)}
              >
                {data.checkpointReason === "requested_since_overrides_checkpoint"
                  ? "Suggested checkpoint (not used)"
                  : "Check-in comment"}
              </a>
            )}
          </div>
          <Tabs defaultValue="changes" className="flex min-h-0 min-w-0 flex-1 flex-col">
            <TabList aria-label="Status details" className="shrink-0 !gap-x-0 !gap-y-0 sm:!gap-x-2">
              <Tab value="changes">State changes</Tab>
              <Tab value="filed">Filed ({data.filed.length})</Tab>
              <Tab value="pulls">Pull requests</Tab>
              <Tab value="asks">Asks</Tab>
              <Tab value="notes">Status quotes</Tab>
            </TabList>
            <TabPanel value="changes" className="flex min-h-0 flex-1 flex-col pt-2">
              <ActivityTable
                rows={data.changes.map((r) => ({
                  ...r,
                  title: titles.get(r.issue) ?? "",
                  sameDay: Math.floor(r.time / 86_400_000) === Math.floor(data.readAt / 86_400_000),
                }))}
                columns={changes}
                description="Issue state changes"
                matches="issue or state"
                empty="No state changes in this window."
                initialSorting={[{ id: "time", desc: true }]}
              />
            </TabPanel>
            <TabPanel value="filed" className="flex min-h-0 flex-1 flex-col pt-2">
              <ActivityTable
                rows={data.filed}
                columns={filedColumns}
                description="Issues filed in this window"
                matches="issue or state"
                empty="No issue filings recorded in this window."
                initialSorting={[{ id: "time", desc: true }]}
              />
            </TabPanel>
            <TabPanel value="pulls" className="min-h-0 flex-1 space-y-3 overflow-auto pt-2">
              <section aria-label="Pull requests opened in this window">
                <h2 className="mb-2 font-medium">Opened since check-in</h2>
                <ActivityTable
                  rows={data.opened}
                  columns={openedColumns}
                  description="Pull requests opened in this window"
                  matches="title, credit or state"
                  empty="No openings recorded in this window."
                  initialSorting={[{ id: "opened_at_ms", desc: true }]}
                />
              </section>
              <section aria-label="Open pull requests">
                <h2 className="mb-2 font-medium">Already open</h2>
                <ActivityTable
                  rows={[
                    ...data.open,
                    ...data.unknown.filter(
                      (p) =>
                        !data.opened.some(
                          (opened) => opened.repo === p.repo && opened.number === p.number
                        )
                    ),
                  ]}
                  columns={openColumns}
                  description="Open pull requests and unrecorded states"
                  matches="title, credit or state"
                  empty="No credited pull requests are recorded open."
                  initialSorting={[{ id: "title", desc: false }]}
                />
              </section>
              <section aria-label="Merged pull requests">
                <h2 className="mb-2 font-medium">Merged since check-in</h2>
                <ActivityTable
                  rows={data.merged}
                  columns={mergedColumns}
                  description="Merged pull requests"
                  matches="title or credit"
                  empty="No merges with recorded credit at merge time in this window."
                  initialSorting={[{ id: "merged_at_ms", desc: true }]}
                />
              </section>
            </TabPanel>
            <TabPanel value="asks" className="flex min-h-0 flex-1 flex-col pt-2">
              <ActivityTable
                rows={data.asks}
                columns={askColumns}
                description="Open asks"
                matches="issue or question"
                empty="No open asks recorded."
                initialSorting={[{ id: "at", desc: true }]}
              />
            </TabPanel>
            <TabPanel value="notes" className="flex min-h-0 flex-1 flex-col pt-2">
              <ActivityTable
                rows={data.comments}
                columns={commentColumns}
                description="Latest comments marked Status per issue"
                matches="issue or quote"
                empty="No comments marked Status in this tree."
                initialSorting={[{ id: "at", desc: true }]}
              />
            </TabPanel>
          </Tabs>
        </>
      ) : (
        <ViewState error={query.error} retry={() => void query.refetch()} />
      )}
    </section>
  );
}
