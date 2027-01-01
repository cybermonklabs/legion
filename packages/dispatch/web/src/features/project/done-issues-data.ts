import {
  type AnyUseQueryOptions,
  hashKey,
  type QueryKey,
  queryOptions,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { isInvalidQuery, isMissingOrForbidden } from "../../api/client";
import {
  type DrawnPage,
  donePageQuery,
  everyDoneIssueQuery,
  type FactsByKey,
  factsOf,
  planFactsQuery,
} from "../../api/done-issues";
import { type PageRead, type ReadState, usePageRead } from "../../api/page-error";
import {
  armHandOff,
  causedByReader,
  pressOfWrite,
  pressWriteOut,
} from "../../components/focus-place";
import { ownRead, readOut, usePressOfRead } from "../../hooks/read-button";
import { type ClosedWindow, holdsNoMoment, readWindow } from "../../lib/closed-window";
import { readDeployment } from "../shell/DeploymentResilience";
import type { ListingRead } from "./issues-table-data";
import { columnFilterSpec, narrowsNothing, type View } from "./issues-table-model";
import { DONE_SORT } from "./issues-table-view";
import { useStillListed } from "./still-listed";

const NO_FACTS: FactsByKey = {};
const ASK_AGAIN_MS = 60_000;

const donePartsQuery = () =>
  queryOptions({
    queryKey: ["done-parts"],
    queryFn: (): Promise<"refused" | "served" | "waiting"> =>
      readDeployment().then(
        (deployment) => (deployment === "same" || deployment === "changed" ? "served" : "waiting"),
        () => "waiting"
      ),
    refetchInterval: ({ state }) => (state.data === "waiting" ? ASK_AGAIN_MS : false),
    staleTime: ({ state }) => (state.data === "waiting" ? 0 : Number.POSITIVE_INFINITY),
  });

function inServerOrder(view: View, flagged: boolean): boolean {
  return (
    !flagged &&
    hashKey(view.sorting) === hashKey(DONE_SORT) &&
    view.grouping.length === 0 &&
    narrowsNothing({ ...view, filters: view.filters.filter(({ id }) => id !== "closed") })
  );
}

function useClosedWindow({ filters }: View): ClosedWindow | undefined {
  const value = filters.find(({ id }) => id === "closed")?.value;
  return useMemo(
    () => (value === undefined ? undefined : readWindow(String(value), Date.now())),
    [value]
  );
}

function useLastShown<Data, Key extends QueryKey>(
  options: UseQueryOptions<Data, Error, Data, Key>,
  within: string
) {
  const [last, setLast] = useState({ options, within });
  const query = useQuery(options);
  const before = useQuery({ ...last.options, enabled: false });
  const beforeRead = usePageRead(last.options.queryKey, before);
  if (query.data !== undefined && hashKey(last.options.queryKey) !== hashKey(options.queryKey)) {
    setLast({ options, within });
  }
  const held = last.within === within && !beforeRead.replaced ? before.data : undefined;
  const data = query.data ?? held;
  const { error, fetchStatus, refetch } = query;
  const read = usePageRead(options.queryKey, { data, error, fetchStatus, refetch });
  return { read, shown: read.replaced ? undefined : data };
}

function stateDrawn(state: ReadState, drawn: boolean): ReadState {
  if (state.error === undefined || isInvalidQuery(state.error)) {
    return { kind: drawn ? "current" : "loading", replaced: false };
  }
  if (state.kind === "refused") return state;
  return { error: state.error, kind: drawn ? "old" : "failed", replaced: !drawn };
}

const NOT_ASKED: ReadState = { kind: "loading", replaced: false };

function readDrawn(read: PageRead, drawn: boolean, asked: boolean): PageRead {
  const { ended, fetchStatus, hash, refetch } = read;
  const state = (now: ReadState) => stateDrawn(asked ? now : NOT_ASKED, drawn);
  return {
    ...state(read),
    ended: asked && !isInvalidQuery(ended.error) ? ended : { error: null },
    fetchStatus,
    hash,
    refetch,
    stateNow: () => state(read.stateNow()),
  };
}

function useServedUntilRefused({ error }: ReadState): void {
  const client = useQueryClient();
  const refused = isInvalidQuery(error);
  useEffect(() => {
    if (refused) client.setQueryData(donePartsQuery().queryKey, "refused");
  }, [client, refused]);
}

export type OnNotReadable = (refused: AnyUseQueryOptions) => void;

function useNotReadable(
  { error }: ReadState,
  query: AnyUseQueryOptions,
  onNotReadable: OnNotReadable | undefined
): void {
  const refused = isMissingOrForbidden(error);
  useLayoutEffect(() => {
    if (refused) onNotReadable?.({ ...query, enabled: true });
  });
}

function usePressOfDone(done: DoneIssues, facts: PageRead): void {
  const { asked, read } = done;
  const out = asked !== undefined && (done.out || readOut(facts));
  const refused = done.refused || isMissingOrForbidden(facts.error);
  const { begin } = usePressOfRead([ownRead(out, read?.error ?? facts.error)]);
  const outNow = useRef(out);
  outNow.current = out;
  const pressed = useRef(false);
  useLayoutEffect(() => {
    const press = asked !== undefined && outNow.current ? pressOfWrite() : null;
    if (press === null) return;
    pressed.current = true;
    begin(press, pressWriteOut(press));
  }, [asked, begin]);
  useLayoutEffect(() => {
    const { activeElement } = document;
    if (!refused || !pressed.current || activeElement === null) return;
    if (activeElement !== document.body && !causedByReader(activeElement)) {
      armHandOff(activeElement);
    }
  });
  useEffect(() => {
    if (!out) pressed.current = false;
  }, [out]);
}

export interface TurnedPage {
  readonly from: { readonly pageIndex: number; readonly pageSize: number };
  readonly reading: "next" | "other" | "previous" | undefined;
}

function turnedPage(
  shown: DrawnPage | undefined,
  asked: { readonly limit: number; readonly offset: number },
  out: boolean
): TurnedPage | undefined {
  if (shown === undefined || (shown.limit === asked.limit && shown.offset === asked.offset)) {
    return undefined;
  }
  const { limit, offset } = shown;
  const step = asked.limit !== limit ? "other" : asked.offset > offset ? "next" : "previous";
  return {
    from: { pageIndex: Math.floor(offset / limit), pageSize: limit },
    reading: out ? step : undefined,
  };
}

export interface DoneIssues {
  readonly asked: string | undefined;
  readonly facts: FactsByKey;
  readonly factsServed: boolean;
  readonly out: boolean;
  readonly read: ListingRead | undefined;
  readonly refused: boolean;
  readonly serverPage: { readonly rowCount: number } | undefined;
  readonly turned: TurnedPage | undefined;
  readonly uncounted: PageRead | undefined;
}

export function useDoneIssues(
  project: string,
  {
    enabled,
    flagged,
    onNotReadable,
    openFilter,
    view,
  }: {
    enabled: boolean;
    flagged: boolean;
    onNotReadable: OnNotReadable | undefined;
    openFilter: string | undefined;
    view: View;
  }
): DoneIssues {
  const window = useClosedWindow(view);
  const impossible = holdsNoMoment(window);
  const asks = enabled && !impossible;
  const ordered = inServerOrder(view, flagged);
  const parts = useQuery({ ...donePartsQuery(), enabled: asks }).data;
  const served = parts === "served";
  const paging = asks && ordered && served;
  const counting = openFilter !== undefined && columnFilterSpec(openFilter)?.kind === "picks";
  const readsEvery = asks && (!ordered || (parts !== undefined && !served) || counting);
  const within = hashKey([project, window]);

  const asking = { limit: view.pageSize, offset: view.page * view.pageSize };
  const pageQuery = { ...donePageQuery(project, window, asking), enabled: paging };
  const { read: page, shown } = useLastShown(pageQuery, within);
  const everyQuery = { ...everyDoneIssueQuery(project, window), enabled: readsEvery };
  const everyAnswer = useQuery(everyQuery);
  const every = usePageRead(everyQuery.queryKey, everyAnswer);
  const everyItems = readsEvery && !every.replaced ? everyAnswer.data : undefined;
  const [uncountedIn, setUncountedIn] = useState<string>();
  const uncountedNow =
    paging && every.error !== undefined && (counting || uncountedIn === within)
      ? within
      : undefined;
  if (uncountedNow !== uncountedIn) setUncountedIn(uncountedNow);
  const everyRow = useMemo(
    () => everyItems && { items: everyItems, total: everyItems.length },
    [everyItems]
  );
  const whole =
    !paging || (counting && everyRow !== undefined && everyRow.total > view.page * view.pageSize);
  const source = whole ? every : page;
  const answer = whole ? everyRow : shown;
  const uncounted = !whole && uncountedNow !== undefined ? every : undefined;
  const refusedRead = [paging ? page : undefined, asks ? every : undefined].find((read) =>
    isMissingOrForbidden(read?.error)
  );
  const failing =
    refusedRead ?? (source.error === undefined && uncounted !== undefined ? uncounted : source);
  const reading =
    source.error !== undefined && uncounted !== undefined && readOut(uncounted)
      ? uncounted
      : source;
  const asked = paging || readsEvery;
  const refusable = asked ? failing : NOT_ASKED;
  useServedUntilRefused(refusable);
  const refusableQuery = failing === every ? everyQuery : pageQuery;
  useNotReadable(refusable, refusableQuery, onNotReadable);

  const none = answer?.total === 0 ? answer : undefined;
  const listed = useStillListed(project, none);
  const known = answer !== undefined && (none === undefined || listed);
  const beyondTheLastPage = known && answer.items.length === 0 && answer.total > 0;
  const settled = impossible || (known && !beyondTheLastPage);
  const rows = useMemo(
    () => (answer?.items ?? []).filter(({ status }) => status === "done"),
    [answer]
  );
  const rowCount = whole || !known ? undefined : answer.total;
  const facts = useMemo(
    () => (paging && shown !== undefined ? factsOf(shown.items) : NO_FACTS),
    [paging, shown]
  );
  const read: ListingRead | undefined = enabled
    ? {
        ...readDrawn(source, settled, asked),
        allIn: settled && whole,
        data: settled ? rows : undefined,
        fetchStatus: reading.fetchStatus,
        refetch: (options) => {
          void uncounted?.refetch(options);
          return source.refetch(options);
        },
        total: answer?.total,
      }
    : undefined;
  return {
    asked: enabled ? hashKey([view, openFilter ?? null]) : undefined,
    facts,
    factsServed: served,
    out: read?.kind === "loading" || [page, every].some(readOut),
    read,
    refused: isMissingOrForbidden(refusable.error),
    serverPage: rowCount === undefined ? undefined : { rowCount },
    turned: whole ? undefined : turnedPage(shown, asking, readOut(page)),
    uncounted,
  };
}

export function usePlanFacts(
  project: string,
  done: DoneIssues,
  keys: readonly string[],
  onNotReadable: OnNotReadable | undefined
): { readonly facts: FactsByKey; readonly read: PageRead } {
  const { facts, factsServed } = done;
  const asked = factsServed ? keys.filter((key) => facts[key] === undefined).sort() : [];
  const query = { ...planFactsQuery(project, asked), enabled: asked.length > 0 };
  const { read, shown } = useLastShown(query, project);
  useServedUntilRefused(read);
  useNotReadable(read, query, onNotReadable);
  const known = useMemo(() => ({ ...shown, ...facts }), [facts, shown]);
  const drawn = readDrawn(
    read,
    asked.every((key) => known[key] !== undefined),
    asked.length > 0
  );
  usePressOfDone(done, drawn);
  return { facts: known, read: drawn };
}
