import {
  AssistantRuntimeProvider,
  type ChatModelAdapter,
  ComposerPrimitive,
  MessagePrimitive,
  ThreadPrimitive,
  useAui,
  useAuiState,
  useLocalRuntime,
} from "@assistant-ui/react";
import { Button, Collapsible, CopyButton } from "@legion/design/ui";
import {
  type ColumnDef,
  flexRender,
  getCoreRowModel,
  getFilteredRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  useReactTable,
} from "@tanstack/react-table";
import { useEffect, useMemo, useRef, useState } from "react";
import type { AskAnswer, AskReceipt, AskStage, Row } from "../../../../server/ask";
import { scopeParams } from "../../lib/api";
import { useTimeWindow } from "../../lib/time-window";
import { Metric, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";

function display(value: unknown): string {
  if (value === null || value === undefined) return "—";
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}

function Results({ rows }: { rows: Row[] }) {
  const columns = useMemo<ColumnDef<Row>[]>(
    () =>
      Object.keys(rows[0] ?? {}).map((key) => ({
        id: key,
        accessorFn: (row) => row[key],
        header: key.replaceAll("_", " ").replace(/^./, (letter) => letter.toUpperCase()),
        cell: (info) => display(info.getValue()),
      })),
    [rows]
  );
  const [globalFilter, setFilter] = useState("");
  const table = useReactTable({
    data: rows,
    columns,
    state: { globalFilter },
    onGlobalFilterChange: setFilter,
    globalFilterFn: (row, column, query: string) =>
      display(row.getValue(column)).toLowerCase().includes(query.toLowerCase()),
    getColumnCanGlobalFilter: () => true,
    getCoreRowModel: getCoreRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
    initialState: { pagination: { pageIndex: 0, pageSize: 15 } },
  });
  const matching = table.getFilteredRowModel().rows.length;
  const start = table.getState().pagination.pageIndex * 15;
  return (
    <div className="min-w-0 rounded-xl border border-border text-sm">
      {rows.length > 15 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-3 py-2">
          <input
            aria-label="Filter all result columns"
            placeholder="Filter results"
            className="min-h-10 min-w-0 rounded-md border border-border bg-surface px-2 focus-visible:outline-2 focus-visible:outline-accent"
            value={globalFilter}
            onChange={(event) => setFilter(event.target.value)}
          />
          <span className="text-xs text-text-muted">
            {matching} of {rows.length} rows
          </span>
        </div>
      ) : null}
      <section aria-label="Query results" className="overflow-x-auto">
        <table className="w-full min-w-max border-collapse text-left">
          <thead className="bg-bg text-xs text-text-muted">
            {table.getHeaderGroups().map((group) => (
              <tr key={group.id}>
                {group.headers.map((header) => {
                  const sorted = header.column.getIsSorted();
                  return (
                    <th
                      key={header.id}
                      scope="col"
                      aria-sort={
                        sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : "none"
                      }
                      className="px-3 py-1"
                    >
                      <button
                        type="button"
                        onClick={header.column.getToggleSortingHandler()}
                        className="inline-flex min-h-10 items-center gap-2 font-medium hover:text-text focus-visible:outline-2 focus-visible:outline-accent"
                      >
                        {flexRender(header.column.columnDef.header, header.getContext())}
                        <span aria-hidden="true">
                          {sorted === "asc" ? "↑" : sorted === "desc" ? "↓" : "↕"}
                        </span>
                      </button>
                    </th>
                  );
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {table.getRowModel().rows.map((row) => (
              <tr key={row.id} className="border-t border-border">
                {row.getVisibleCells().map((cell) => (
                  <td
                    key={cell.id}
                    className="max-w-[min(32rem,65vw)] px-3 py-2 align-top break-words"
                  >
                    {flexRender(cell.column.columnDef.cell, cell.getContext())}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </section>
      {matching === 0 ? (
        <p className="px-3 py-2 text-text-muted">No rows match this filter.</p>
      ) : null}
      {table.getPageCount() > 1 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border px-3 py-2">
          <span className="text-xs text-text-muted">
            {start + 1}–{Math.min(start + 15, matching)} of {matching}
          </span>
          <div className="flex gap-1">
            <Button
              variant="ghost"
              refused={!table.getCanPreviousPage() ? "This is the first page." : undefined}
              onClick={() => table.previousPage()}
            >
              Previous
            </Button>
            <Button
              variant="ghost"
              refused={!table.getCanNextPage() ? "This is the last page." : undefined}
              onClick={() => table.nextPage()}
            >
              Next
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function UserMessage() {
  return (
    <MessagePrimitive.Root className="ml-auto max-w-[88%] rounded-2xl rounded-br-md border border-border bg-bg px-4 py-2.5 text-sm leading-relaxed break-words">
      <MessagePrimitive.Parts />
    </MessagePrimitive.Root>
  );
}

const utcTime = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

function ReadReceipt({ receipt }: { receipt: AskReceipt }) {
  const { scope, window, controls } = receipt;
  const target =
    scope.mode === "tree"
      ? `${scope.issueCount === null ? "Unresolved tree" : `${scope.issueCount} issues`} · ${scope.roots.join(", ")}`
      : "All projects";
  return (
    <div className="space-y-1 text-xs text-text-muted">
      <p>
        {target}
        {scope.mode === "tree" && !scope.bindingUsed ? " · Tree binding not used" : ""}
      </p>
      <p>
        {window.bindingUsed ? "Window" : "Window not referenced"}:{" "}
        {utcTime.format(new Date(window.from))} – {utcTime.format(new Date(window.to))} UTC (
        {window.source})
      </p>
      <Collapsible label="Read checks">
        <ul className="space-y-1">
          {controls.map((control, index) => (
            <li key={`${control.stage}-${index}`}>
              {control.stage.replaceAll("-", " ")}:{" "}
              {control.outcome === "ok"
                ? "checked"
                : control.outcome === "empty"
                  ? "no rows"
                  : "failed"}
              {control.attempt ? ` (attempt ${control.attempt})` : ""}
              {control.detail ? ` — ${control.detail}` : ""}
            </li>
          ))}
        </ul>
      </Collapsible>
    </div>
  );
}

function AnswerMessage() {
  const answer = useAuiState(
    (state) => state.message.metadata.custom.answer as AskAnswer | undefined
  );
  const failure = useAuiState(
    (state) =>
      state.message.metadata.custom.failure as
        | { stage?: AskStage; receipt?: AskReceipt }
        | undefined
  );
  const receipt = answer?.receipt ?? failure?.receipt;
  return (
    <MessagePrimitive.Root className="min-w-0 space-y-3 rounded-2xl rounded-bl-md border border-border bg-surface p-4 text-sm leading-relaxed sm:p-5">
      <div className="font-medium">
        <MessagePrimitive.Parts />
      </div>
      {failure?.stage ? (
        <p className="text-xs text-text-muted">Failed stage: {failure.stage}</p>
      ) : null}
      {receipt ? <ReadReceipt receipt={receipt} /> : null}
      {answer?.rows.length ? <Results rows={answer.rows} /> : null}
      {answer ? (
        <Collapsible label="SQL">
          <div className="relative overflow-hidden rounded-lg border border-border bg-bg">
            <div className="flex justify-end px-2 pt-2">
              <CopyButton text={answer.sql} label="Copy SQL" />
            </div>
            <pre className="px-3 pb-3 text-xs leading-relaxed wrap-anywhere whitespace-pre-wrap">
              {answer.sql}
            </pre>
          </div>
        </Collapsible>
      ) : null}
    </MessagePrimitive.Root>
  );
}

function StarterQuestions({ tree }: Pick<ViewProps, "tree">) {
  const aui = useAui();
  const roots = [tree.root, ...tree.relatedRoots];
  const selection =
    roots.length > 2
      ? `the ${tree.root} tree and ${tree.relatedRoots.length} related trees`
      : `the ${roots.join(" and ")} ${roots.length === 1 ? "tree" : "trees"}`;
  const demonstrative = roots.length === 1 ? "this tree" : "these trees";
  const starter = [
    `Which pull requests merged in ${selection}?`,
    `Which issues in ${demonstrative} are in progress?`,
    `Which Legion stages started in ${demonstrative}?`,
  ];
  return (
    <ThreadPrimitive.Empty>
      <section className="grid gap-2 sm:grid-cols-3" aria-label="Suggested questions">
        {starter.map((question) => (
          <button
            key={question}
            type="button"
            onClick={() => {
              aui.composer().setText(question);
              document.getElementById("activity-ask-question")?.focus();
            }}
            className="min-h-11 rounded-xl border border-border bg-surface px-3 py-2.5 text-left text-sm leading-snug hover:border-accent focus-visible:outline-2 focus-visible:outline-accent"
          >
            {question}
          </button>
        ))}
      </section>
    </ThreadPrimitive.Empty>
  );
}

function Composer() {
  const busy = useAuiState((state) => state.thread.isRunning);
  const empty = useAuiState((state) => state.composer.isEmpty);
  const aui = useAui();
  useEffect(() => {
    const question = new URLSearchParams(globalThis.location.search).get("question");
    if (question) aui.composer().setText(question.slice(0, 2000));
  }, [aui]);
  return (
    <ComposerPrimitive.Root className="flex items-end gap-2 rounded-xl border border-border bg-surface p-2">
      <ComposerPrimitive.Input
        id="activity-ask-question"
        aria-label="Question about activity"
        placeholder="Ask about activity…"
        maxLength={2_000}
        rows={1}
        className="min-h-11 min-w-0 flex-1 resize-none rounded-lg px-2 py-2.5 text-sm outline-none placeholder:text-text-muted"
      />
      {busy ? (
        <Button variant="secondary" onClick={() => aui.composer().cancel()}>
          Stop
        </Button>
      ) : (
        <Button type="submit" variant="primary" refused={empty ? "Enter a question." : undefined}>
          Ask
        </Button>
      )}
    </ComposerPrimitive.Root>
  );
}

export function AskView({ tree, rootKey, scopeReadAt }: ViewProps) {
  const time = useTimeWindow();
  const [readAt, setReadAt] = useState<number>();
  const scope = scopeParams(rootKey, tree.relatedRoots).toString();
  const request = useRef({ scope, time });
  request.current = { scope, time };
  const adapter = useMemo<ChatModelAdapter>(
    () => ({
      async run({ messages, abortSignal }) {
        const question =
          messages
            .at(-1)
            ?.content.map((part) => (part.type === "text" ? part.text : ""))
            .join("\n")
            .trim() ?? "";
        try {
          const { scope, time } = request.current;
          const response = await fetch(`/api/ask?${scope}`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ question, ...time }),
            signal: abortSignal,
          });
          const body = (await response.json().catch(() => null)) as
            | (AskAnswer & { error?: string; stage?: AskStage })
            | null;
          if (!response.ok) {
            return {
              content: [
                {
                  type: "text",
                  text: body?.error ?? `Ask could not complete the read (HTTP ${response.status}).`,
                },
              ],
              metadata: { custom: { failure: { stage: body?.stage, receipt: body?.receipt } } },
            };
          }
          if (!body || typeof body.reading !== "string")
            throw new Error("Ask did not return a readable answer.");
          const answer: AskAnswer = body;
          setReadAt(Date.now());
          return {
            content: [{ type: "text", text: answer.reading }],
            metadata: { custom: { answer } },
          };
        } catch (error) {
          abortSignal.throwIfAborted();
          return {
            content: [
              {
                type: "text",
                text: error instanceof Error ? error.message : "Ask could not complete this read.",
              },
            ],
          };
        }
      },
    }),
    []
  );
  const runtime = useLocalRuntime(adapter);
  return (
    <section
      aria-labelledby="ask-title"
      className="min-h-0 w-full min-w-0 flex-1 space-y-4 overflow-y-auto"
    >
      <ViewHeading
        id="ask-title"
        question="What can the activity records tell me?"
        readAt={readAt ?? scopeReadAt}
      />
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <Metric value={tree.nodes.length} label="issues in scope" />
        <p className="text-sm text-text-muted">
          Each answer includes the query and records it used.
        </p>
      </div>
      <AssistantRuntimeProvider runtime={runtime}>
        <ThreadPrimitive.Root className="flex min-w-0 flex-col gap-3">
          <ThreadPrimitive.Viewport
            className="min-w-0 space-y-3"
            aria-label="Questions and answers"
          >
            <ThreadPrimitive.Messages
              components={{ UserMessage, AssistantMessage: AnswerMessage }}
            />
            <ThreadPrimitive.If running>
              <p role="status" className="px-1 py-2 text-sm text-text-muted">
                Reading activity records…
              </p>
            </ThreadPrimitive.If>
          </ThreadPrimitive.Viewport>
          <Composer />
          <StarterQuestions tree={tree} />
        </ThreadPrimitive.Root>
      </AssistantRuntimeProvider>
    </section>
  );
}
