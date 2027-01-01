import { EmptyState } from "@legion/design/compositions";
import {
  Button,
  Collapsible,
  Field,
  Icon,
  Input,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
  Tooltip,
} from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FormEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  type PullRow,
  type PullsList,
  pullCreditCoverageReason,
  pullSortLabels,
  pullSortSchema,
  pullStateSchema,
  pullsCoverageSources,
  pullsListSchema,
  unstartedStatuses,
} from "../../../../server/surfaces/pulls/contract";
import { type Selection, selectionParams, type Window } from "../../../../shared/contract";
import { apiRoutes, loadingClass, pullsExperimentEmpty } from "../../../../shared/page-markers";
import { isStaleGeneration } from "../../api";
import { activityPageOptions } from "../../pages";
import { usePageReadRole } from "../../query-client";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { experimentFirstRead } from "../experiment/first-read";
import { absentSentence, absentSources, dashRows, dashSentence, unitSource } from "./coverage";
import { PullDetail } from "./detail";
import {
  type Order,
  type Page,
  type PullTarget,
  pageFields,
  pullKey,
  readPage,
  type StateFilter,
  writePage,
} from "./page";
import { BehindLine, orList, plural, stateLabel, UtcTime, utcParts } from "./parts";
import { listedUnits, PullTable } from "./table";

const orderLabels: Record<Order, string> = { desc: "Descending", asc: "Ascending" };
const stateLabels: Record<StateFilter, string> = { all: "All", ...stateLabel };
const stateOptions: readonly StateFilter[] = ["all", ...pullStateSchema.options];
const cutoffPattern = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}(?::\d{2}(?:\.\d{3})?)?)Z?$/;
const noRows: PullRow[] = [];
const method = "max-w-prose space-y-2 pb-2 text-xs text-text-muted";
const fullRowWhenOpen = "[&>div:has([data-panel-open])]:basis-full";

function WindowRange({ window, wrap = false }: { window: Window; wrap?: boolean }) {
  const from = utcParts(window.from);
  const to = utcParts(window.to);
  const precise = from.day === to.day && from.minute === to.minute;
  return (
    <span className={wrap ? "tabular-nums" : "whitespace-nowrap tabular-nums"}>
      <time dateTime={window.from} title={`${from.day}, ${from.clock} UTC`}>
        {from.day}, {precise ? from.clock : from.minute}
      </time>{" "}
      to{" "}
      <time dateTime={window.to} title={`${to.day}, ${to.clock} UTC`}>
        {from.day === to.day ? "" : `${to.day}, `}
        {precise ? to.clock : to.minute}
      </time>{" "}
      UTC
    </span>
  );
}

function countSpan(selection: Selection, window: Window) {
  if ("hours" in selection.window)
    return selection.window.hours === 168 ? "the last 7 days" : "the last 24 hours";
  return <WindowRange window={window} wrap />;
}

function Choice<T extends string>({
  control,
  label,
  value,
  options,
  labels,
  change,
}: {
  control: string;
  label: string;
  value: T;
  options: readonly T[];
  labels: Record<T, string>;
  change: (value: T) => void;
}) {
  const id = useId();
  return (
    <Select<T>
      value={value}
      items={options.map((option) => ({ value: option, label: labels[option] }))}
      onValueChange={(next) => {
        if (next !== null) change(next);
      }}
    >
      <SelectTrigger
        data-control={control}
        data-value={value}
        sizing="content"
        className="shrink-0 whitespace-nowrap max-[40rem]:gap-1 max-[40rem]:px-2"
        aria-labelledby={`${id}-label ${id}-value`}
      >
        <span id={`${id}-label`} className="text-xs text-text-muted">
          {label}
        </span>
        <SelectValue id={`${id}-value`} className="font-medium" />
        <Icon name="chevron-down" />
      </SelectTrigger>
      <SelectPopup aria-label={label} align="start">
        {options.map((option) => (
          <SelectItem key={option} value={option}>
            {labels[option]}
          </SelectItem>
        ))}
      </SelectPopup>
    </Select>
  );
}

function CutoffControl({
  first,
  observedAt,
  change,
}: {
  first: PullsList | undefined;
  observedAt: string | undefined;
  change: (next: string | null) => void;
}) {
  const [draft, setDraft] = useState("");
  const [invalid, setInvalid] = useState(false);
  function apply(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const match = cutoffPattern.exec(draft.trim());
    const time = match ? Date.parse(`${match[1]}T${match[2]}Z`) : Number.NaN;
    setInvalid(!Number.isFinite(time));
    if (Number.isFinite(time)) change(new Date(time).toISOString());
  }
  const set = observedAt && utcParts(observedAt);

  return (
    <Collapsible label={set ? `Cutoff: ${set.day}, ${set.clock} UTC` : "Cutoff: latest"}>
      <div className={method}>
        {first && (
          <p className="hidden max-[40rem]:block">
            Window: <WindowRange window={first.receipt.window} />.
          </p>
        )}
        <p>
          The window selects events by their source time. The cutoff hides records that the store
          received after it.
        </p>
        {!observedAt && first && (
          <p>
            No cutoff is set. The saved observation is <UtcTime value={first.observedAt} />.
          </p>
        )}
        <form
          className="mt-3 flex flex-wrap items-end gap-2 [&>:first-child]:flex-[0_1_17rem]"
          onSubmit={apply}
        >
          <Field
            label="Cutoff (UTC)"
            description="Example: 2026-12-23 16:10:37.000"
            error={invalid ? "Enter a UTC date and time in the example format." : undefined}
          >
            <Input
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
              autoComplete="off"
              spellCheck={false}
            />
          </Field>
          <Button type="submit">Apply cutoff</Button>
          <Button
            variant="ghost"
            onClick={() => {
              setDraft("");
              setInvalid(false);
              change(null);
            }}
          >
            Clear cutoff
          </Button>
        </form>
      </div>
    </Collapsible>
  );
}

function SearchForm({ value, change }: { value: string; change: (next: string) => void }) {
  const [draft, setDraft] = useState(value);
  return (
    <form
      className="flex min-w-0 flex-[1_1_16rem] items-end gap-2 [&>:first-child]:flex-1 max-[40rem]:basis-[10rem] max-[40rem]:[&_input]:min-h-11 max-[40rem]:[&_label]:sr-only"
      onSubmit={(event) => {
        event.preventDefault();
        const next = draft.trim();
        if (next !== value) change(next);
      }}
    >
      <Field label="Search">
        <Input
          type="search"
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
          placeholder="Title or number"
        />
      </Field>
      <span className="max-[40rem]:hidden">
        <Button type="submit">Search</Button>
      </span>
    </form>
  );
}

function HowWeCount() {
  return (
    <Collapsible label="How we count">
      <div className={method}>
        <p>
          A count includes a record only if its source time is in the window and the store received
          it by the cutoff.
        </p>
        <p>Reviews count submitted reviews. Decisions count approvals and change requests.</p>
        <p>Attempts count started workflow attempts. One attempt can run many jobs.</p>
        <p>
          Requests count workflow attempts whose newest status at the cutoff is{" "}
          {orList(unstartedStatuses)}.
        </p>
        <p>
          The list leaves out checks with no job link and records with no event time. The detail of
          a pull request names them.
        </p>
        <p>
          Zero means that the pull request has records from the source of that count, but none of
          that kind in the window. The sources are reviews for Reviews and Decisions, workflow
          attempts for Attempts and Requests, and jobs for Jobs.
        </p>
        <p>A dash means that the pull request has no record from that source at the cutoff.</p>
        <p>
          A dash can also mean that the store did not keep a state. The store keeps only the newest
          status of each workflow attempt and job. Sometimes an attempt in the window starts before
          the cutoff, but the store receives its newest status after the cutoff. Then the state of
          the attempt at the cutoff is unknown, and Attempts and Requests show a dash. Jobs shows a
          dash in the same case for a job.
        </p>
      </div>
    </Collapsible>
  );
}

function PageHeader({ first, children }: { first: PullsList | undefined; children?: ReactNode }) {
  return (
    <div className="mb-4 flex flex-wrap items-end justify-between gap-x-6 gap-y-2 max-[40rem]:mb-2 max-[40rem]:items-center max-[40rem]:justify-start max-[40rem]:gap-x-3">
      {first && <CoverageNotice receipt={first.receipt} compactWhenClosed />}
      {children}
    </div>
  );
}

function pullHref(selection: Selection, page: Page, pull: PullTarget) {
  const params = selectionParams(selection);
  for (const [key, value] of writePage({ ...page, pull })) params.set(key, value);
  return `/pulls?${params}`;
}

function PullsView({ selection, onWindowRead, queryParameters, setQueryParameters }: SurfaceProps) {
  const page = readPage(queryParameters);
  const { q, state, sort, order, observedAt } = page;
  const experiments = selection.scope.kind === "experiments";
  const heading = useRef<HTMLHeadingElement>(null);
  const listHeading = useRef<HTMLHeadingElement>(null);
  const workspace = useRef<HTMLDivElement>(null);
  const invoker = useRef<{ key: string; scrollY: number }>(null);
  const opened = useRef<string | null>(null);
  const [lastKey, setLastKey] = useState<string>();
  const client = useQueryClient();
  const [role, markDrawn] = usePageReadRole(selection);
  const options = activityPageOptions(
    apiRoutes.pulls,
    pullsListSchema,
    selection,
    {
      sort,
      order,
      ...(q ? { q } : {}),
      ...(state === "all" ? {} : { state }),
      ...(observedAt ? { observedAt } : {}),
    },
    (value) => value,
    role,
    !experiments
  );
  const query = useInfiniteQuery(options);
  const first = query.data?.pages[0];
  markDrawn(first !== undefined);
  const availableWindow = first?.receipt.window;
  useEffect(() => {
    if (availableWindow) onWindowRead({ selection, window: availableWindow });
  }, [availableWindow, onWindowRead, selection]);
  const receipt = first?.receipt;
  const absent = useMemo(() => absentSources(receipt), [receipt]);
  const absence = absentSentence(absent);
  const rows = useMemo(
    () => query.data?.pages.flatMap((value) => value.rows) ?? noRows,
    [query.data]
  );
  const dashed = dashRows(
    rows,
    listedUnits.filter((unit) => !absent.has(unitSource[unit]))
  );
  const dashes = dashSentence(dashed, rows.length, !query.hasNextPage);
  const target = page.pull;
  const targetKey = target && pullKey(target);
  const targetRow = targetKey ? rows.find((row) => pullKey(row) === targetKey) : undefined;
  const stale = isStaleGeneration(query.error);
  const reload = () => void client.resetQueries({ queryKey: options.queryKey, exact: true });

  function update(change: Partial<Page>) {
    setQueryParameters(writePage({ ...readPage(queryParameters), ...change }));
  }

  const inspect = useCallback(
    (pull: PullRow) => {
      invoker.current = { key: pullKey(pull), scrollY: window.scrollY };
      setQueryParameters(writePage({ ...readPage(queryParameters), pull }));
    },
    [queryParameters, setQueryParameters]
  );
  const href = useCallback(
    (pull: PullRow) => pullHref(selection, readPage(queryParameters), pull),
    [selection, queryParameters]
  );

  useLayoutEffect(() => {
    const previous = opened.current;
    opened.current = targetKey ?? "";
    const stacked = () =>
      workspace.current !== null &&
      getComputedStyle(workspace.current).gridTemplateColumns.trim().split(/\s+/).length === 1;
    if (targetKey) {
      setLastKey(targetKey);
      if (previous !== null && targetKey !== previous)
        heading.current?.focus({ preventScroll: !stacked() });
      return;
    }
    if (!previous) return;
    const source = invoker.current?.key === previous ? invoker.current : null;
    let frames = 0;
    const restore = () => {
      if (document.activeElement && document.activeElement !== document.body) return;
      if (frames === 0 && source && stacked()) window.scrollTo(0, source.scrollY);
      const row = document.getElementById(`pulls-row-${previous}`);
      if (row) row.focus({ preventScroll: source !== null });
      else if (frames++ >= 10) listHeading.current?.focus({ preventScroll: true });
      else requestAnimationFrame(restore);
    };
    requestAnimationFrame(restore);
  }, [targetKey]);

  const main = "group/pulls w-full wrap-anywhere";
  if (experiments)
    return (
      <main className={main}>
        <EmptyState
          label="Pull requests for experiments"
          marks={pullsExperimentEmpty}
          message="This page lists pull requests by the issues that credit them, and experiments have no issue records. To see pull requests here, select an issue tree or a project."
        />
        <p className="mt-3 text-sm">
          <a
            className="text-primary underline"
            href={`${experimentFirstRead.path}?${selectionParams(selection)}`}
          >
            Experiment
          </a>{" "}
          lists the pull requests merged in the repositories of the selected experiments.
        </p>
      </main>
    );

  return (
    <main className={main} data-detail={target ? "" : undefined}>
      <PageHeader first={first}>
        <div
          className={`flex basis-full flex-wrap items-center gap-x-4 gap-y-1 border-y border-border py-2 max-[40rem]:hidden ${fullRowWhenOpen}`}
        >
          {first && (
            <p className="text-xs text-text-muted max-[40rem]:hidden">
              <span className="font-semibold text-text">Window</span>{" "}
              <WindowRange window={first.receipt.window} />
            </p>
          )}
          <CutoffControl
            first={first}
            observedAt={observedAt}
            change={(next) => update({ observedAt: next ?? undefined })}
          />
        </div>
      </PageHeader>
      {query.isPending && (
        <p className={loadingClass} role="status">
          Loading pull requests…
        </p>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload pull requests" : "Retry pull requests"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      <div
        ref={workspace}
        className="grid grid-cols-[minmax(0,1fr)_minmax(20rem,23rem)] items-start gap-6 max-[62rem]:grid-cols-1 max-[62rem]:group-data-[detail]/pulls:gap-y-0"
      >
        <section
          className="@container min-w-0 max-[62rem]:group-data-[detail]/pulls:invisible max-[62rem]:group-data-[detail]/pulls:h-0 max-[62rem]:group-data-[detail]/pulls:overflow-hidden"
          aria-labelledby="pulls-list-title"
        >
          <div className={`flex flex-wrap items-center justify-between gap-x-4 ${fullRowWhenOpen}`}>
            <h2
              id="pulls-list-title"
              ref={listHeading}
              tabIndex={-1}
              data-total={first?.total}
              data-dashes={first ? dashed : undefined}
              className="text-sm font-semibold max-[40rem]:text-xs"
            >
              {first && first.total > 0 ? (
                <>
                  {plural(first.total, "pull request", "pull requests")} found for{" "}
                  {first.receipt.scope.kind === "all" ? "all projects" : first.receipt.label}
                  {q || state !== "all" ? " with these filters" : ""}.{" "}
                  <span className="font-normal text-text-muted" data-absent={[...absent].join(" ")}>
                    Counts are for {countSpan(selection, first.receipt.window)}.
                    {absence && ` ${absence}`}
                  </span>
                </>
              ) : (
                "Results"
              )}
            </h2>
            <div className="max-[40rem]:hidden">
              <HowWeCount />
            </div>
          </div>
          <div className="mt-2 mb-3 flex flex-wrap items-end gap-x-3 gap-y-2 max-[40rem]:mt-1 max-[40rem]:mb-2 max-[40rem]:gap-y-1">
            <SearchForm key={q} value={q} change={(next) => update({ q: next })} />
            <div className="hidden has-[[data-panel-open]]:basis-full max-[40rem]:block max-[40rem]:[&_button]:min-h-11">
              <CutoffControl
                first={first}
                observedAt={observedAt}
                change={(next) => update({ observedAt: next ?? undefined })}
              />
            </div>
            <div className="flex flex-wrap gap-2 max-[40rem]:gap-1 max-[40rem]:[&_button]:min-h-11 max-[40rem]:[&_button]:min-w-11">
              <Choice
                control="state"
                label="State"
                value={state}
                options={stateOptions}
                labels={stateLabels}
                change={(next) => update({ state: next })}
              />
              <Choice
                control="sort"
                label="Sort"
                value={sort}
                options={pullSortSchema.options}
                labels={pullSortLabels}
                change={(next) => update({ sort: next })}
              />
              <Tooltip
                label={`${orderLabels[order]}. Select for ${orderLabels[order === "desc" ? "asc" : "desc"].toLowerCase()}.`}
              >
                <Button
                  data-control="order"
                  data-value={order}
                  aria-label={`Order: ${orderLabels[order]}`}
                  onClick={() => update({ order: order === "desc" ? "asc" : "desc" })}
                >
                  {order === "desc" ? "↓" : "↑"}
                </Button>
              </Tooltip>
            </div>
          </div>
          {first?.behind && (
            <p className="mb-2 text-xs text-text">
              <BehindLine behind={first.behind} />
            </p>
          )}
          {dashes && (
            <p className="mb-2 text-xs text-text-muted max-[40rem]:hidden" data-dash-sentence="">
              {dashes}
            </p>
          )}
          {first && rows.length === 0 && (
            <EmptyState
              label="Unknown pull request coverage"
              marks={{ "data-empty": q || state !== "all" ? "filters" : "scope" }}
              message={
                first.receipt.coverage.find(
                  ({ source, state }) =>
                    source === pullsCoverageSources.credit && state !== "complete"
                )?.detail ?? pullCreditCoverageReason
              }
            />
          )}
          {first && rows.length > 0 && (
            <PullTable
              rows={rows}
              total={first.total}
              active={targetKey}
              keep={targetKey ?? lastKey}
              absent={absent}
              href={href}
              inspect={inspect}
            />
          )}
          {query.hasNextPage && !query.isFetchNextPageError && (
            <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2 text-xs text-text-muted">
              <Button
                variant="secondary-compact"
                pending={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}
              >
                Load more pull requests
              </Button>
              {first && (
                <span>
                  {rows.length.toLocaleString()} of {first.total.toLocaleString()} loaded
                </span>
              )}
            </div>
          )}
          <div className="mt-3 hidden max-[40rem]:block">
            <HowWeCount />
          </div>
        </section>
        {target && targetKey ? (
          <PullDetail
            key={targetKey}
            selection={selection}
            first={first}
            target={target}
            row={targetRow}
            heading={heading}
            cutoff={observedAt}
            close={() => update({ pull: undefined })}
            reload={reload}
          />
        ) : (
          <div className="sticky top-2 min-w-0 max-[62rem]:hidden">
            <EmptyState
              label="No pull request selected"
              message="Select a pull request to see its reviews, workflow runs, and jobs in time order."
            />
          </div>
        )}
      </div>
    </main>
  );
}

export default {
  path: "/pulls",
  label: "Pull requests",
  order: 20,
  queryParameters: pageFields,
  Component: PullsView,
} satisfies SurfaceDescriptor;

export const plantedHere = <p className="mt-0.5" />;
