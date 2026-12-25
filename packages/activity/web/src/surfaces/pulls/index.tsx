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
  pullSortLabels,
  pullSortSchema,
  pullStateSchema,
  pullsListSchema,
} from "../../../../server/surfaces/pulls/contract";
import type { Window } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { activityPageOptions } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { absentSentence, absentSources } from "./coverage";
import { PullDetail } from "./detail";
import {
  type Order,
  type Page,
  pageFields,
  pullKey,
  readPage,
  type StateFilter,
  writePage,
} from "./page";
import { stateLabel, UtcTime, utcParts } from "./parts";
import { PullTable } from "./table";
import "./pulls.css";

const orderLabels: Record<Order, string> = { desc: "Descending", asc: "Ascending" };
const stateLabels: Record<StateFilter, string> = { all: "All", ...stateLabel };
const stateOptions: readonly StateFilter[] = ["all", ...pullStateSchema.options];
// Keep in step with the single-column breakpoint in pulls.css.
const stacked = "(width < 62rem)";
const cutoffPattern = /^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}(?::\d{2}(?:\.\d{3})?)?)Z?$/;
const noRows: PullRow[] = [];

/** One "UTC" for the range keeps the line short enough for one phone line. */
function WindowRange({ window }: { window: Window }) {
  const from = utcParts(window.from);
  const to = utcParts(window.to);
  return (
    <span className="whitespace-nowrap tabular-nums">
      <time dateTime={window.from}>
        {from.day}, {from.clock}
      </time>{" "}
      to{" "}
      <time dateTime={window.to}>
        {to.day}, {to.clock}
      </time>{" "}
      UTC
    </span>
  );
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
        sizing="content"
        className="shrink-0 whitespace-nowrap"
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

/**
 * The cutoff's value is its button label, so the value and the control take one line. The panel
 * repeats the window on the phone, where the window line is hidden to keep the list in view.
 */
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
      <div className="pulls-method">
        {first && (
          <p className="pulls-panel-window">
            Window: <WindowRange window={first.receipt.window} />.
          </p>
        )}
        <p>
          The window selects events by their source time. The cutoff hides records that the store
          received after it.
        </p>
        {!observedAt && first && (
          <p>
            No cutoff is set. The list includes every record that the store received by{" "}
            <UtcTime value={first.observedAt} />.
          </p>
        )}
        <form className="pulls-cutoff-form" onSubmit={apply}>
          <Field
            label="Cutoff (UTC)"
            description="Example: 2026-12-23 16:10:17.000"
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

/** Keyed by the applied search, so back and forward reset the draft to the address. */
function SearchForm({ value, change }: { value: string; change: (next: string) => void }) {
  const [draft, setDraft] = useState(value);
  return (
    <form
      className="pulls-search"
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
          placeholder="Title, repository, or number"
        />
      </Field>
      <Button type="submit">Search</Button>
    </form>
  );
}

function PullsView({ selection, onWindowRead, queryParameters, setQueryParameters }: SurfaceProps) {
  const page = readPage(queryParameters);
  const { q, state, sort, order, observedAt } = page;
  const heading = useRef<HTMLHeadingElement>(null);
  const listHeading = useRef<HTMLHeadingElement>(null);
  const invoker = useRef<{ key: string; scrollY: number }>(null);
  // Null until the effect first runs: a page load that opens a detail leaves focus where it is.
  const opened = useRef<string | null>(null);
  const [lastKey, setLastKey] = useState<string>();
  const client = useQueryClient();
  const options = activityPageOptions(
    "/api/pulls",
    pullsListSchema,
    selection,
    {
      sort,
      order,
      ...(q ? { q } : {}),
      ...(state === "all" ? {} : { state }),
      ...(observedAt ? { observedAt } : {}),
    },
    (value) => value
  );
  const query = useInfiniteQuery(options);
  const first = query.data?.pages[0];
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

  // The address alone opens and closes the detail: a row, the close button, back and forward,
  // and a scope change all arrive here, so focus moves in one place.
  useLayoutEffect(() => {
    const previous = opened.current;
    opened.current = targetKey ?? "";
    if (targetKey) {
      setLastKey(targetKey);
      if (previous !== null && targetKey !== previous)
        heading.current?.focus({ preventScroll: !matchMedia(stacked).matches });
      return;
    }
    if (!previous) return;
    const source = invoker.current?.key === previous ? invoker.current : null;
    let frames = 0;
    // On one column the list was hidden, so the virtual list renders its rows again only after
    // it measures itself; wait a few frames for the row before falling back to the list heading.
    // Focus moves only from the closed detail: a scope change leaves focus on the scope control.
    const restore = () => {
      if (document.activeElement && document.activeElement !== document.body) return;
      if (frames === 0 && source && matchMedia(stacked).matches) window.scrollTo(0, source.scrollY);
      const button = document.getElementById(`pulls-row-${previous}`);
      if (button) button.focus({ preventScroll: source !== null });
      else if (frames++ >= 10) listHeading.current?.focus({ preventScroll: true });
      else requestAnimationFrame(restore);
    };
    requestAnimationFrame(restore);
  }, [targetKey]);

  return (
    <main className="pulls" data-detail={target ? "" : undefined}>
      <header className="pulls-head">
        <div className="pulls-title">
          <p className="eyebrow">Activity explorer</p>
          <h1>Pull requests</h1>
          <p className="pulls-subtitle">
            {first?.receipt.label ?? "Pull requests credited to issues in scope"}
          </p>
        </div>
        {first && <CoverageNotice receipt={first.receipt} />}
      </header>
      <div className="pulls-clocks">
        {first && (
          <p className="pulls-window">
            <span>Window</span> <WindowRange window={first.receipt.window} />
          </p>
        )}
        <CutoffControl
          first={first}
          observedAt={observedAt}
          change={(next) => update({ observedAt: next ?? undefined })}
        />
      </div>
      {query.isPending && (
        <p className="loading" role="status">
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
      <div className="pulls-workspace">
        <section className="pulls-master" aria-labelledby="pulls-list-title">
          <div className="pulls-list-head">
            <h2 id="pulls-list-title" ref={listHeading} tabIndex={-1}>
              {first
                ? `${first.total.toLocaleString()} ${first.total === 1 ? "pull request" : "pull requests"}`
                : "Results"}
            </h2>
            <Collapsible label="How we count">
              <div className="pulls-method">
                <p>
                  A count includes a record only if its source time is in the window and the store
                  received it by the cutoff.
                </p>
                <p>
                  Reviews count submitted reviews. Decisions count approvals and change requests.
                </p>
                <p>Attempts count started workflow attempts. One attempt can run many jobs.</p>
                <p>
                  Requests count unstarted workflow requests: workflow attempts that were requested
                  or queued and had not started at the cutoff.
                </p>
                <p>Unresolved counts checks with no job link and records with no event time.</p>
                <p>
                  Unknown means the store has no record of that kind for the pull request by the
                  cutoff. Zero means records of that kind exist, but none fall in the window.
                </p>
              </div>
            </Collapsible>
          </div>
          <div className="pulls-toolbar">
            <SearchForm key={q} value={q} change={(next) => update({ q: next })} />
            <div className="pulls-filters">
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
                  aria-label={`Order: ${orderLabels[order]}`}
                  onClick={() => update({ order: order === "desc" ? "asc" : "desc" })}
                >
                  {order === "desc" ? "↓" : "↑"}
                </Button>
              </Tooltip>
            </div>
          </div>
          {absence && (
            <p className="pulls-absent" data-absent="">
              {absence}
            </p>
          )}
          {first && rows.length === 0 && (
            <EmptyState
              label="Empty pull requests list"
              message={
                q || state !== "all"
                  ? "No pull requests match these filters."
                  : "No pull requests in this scope."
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
              inspect={inspect}
            />
          )}
          {query.hasNextPage && !query.isFetchNextPageError && (
            <div className="pulls-load-more">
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
        </section>
        {target && targetKey ? (
          <PullDetail
            key={targetKey}
            selection={selection}
            first={first}
            target={target}
            row={targetRow}
            heading={heading}
            close={() => update({ pull: undefined })}
            reload={reload}
          />
        ) : (
          <div className="pulls-inspector-empty">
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
