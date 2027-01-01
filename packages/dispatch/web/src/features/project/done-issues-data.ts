import {
  hashKey,
  type QueryKey,
  queryOptions,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useState } from "react";

import { isInvalidQuery, isMissingOrForbidden } from "../../api/client";
import {
  donePageQuery,
  everyDoneIssueQuery,
  type FactsByKey,
  factsOf,
  planFactsQuery,
} from "../../api/done-issues";
import { projectsQuery } from "../../api/queries";
import { readAfresh } from "../../api/query-client";
import { type ClosedWindow, holdsNoMoment, readWindow } from "../../lib/closed-window";
import { readDeployment } from "../shell/DeploymentResilience";
import type { ListingRead } from "./issues-table-data";
import { columnFilterSpec, narrowsNothing, type View } from "./issues-table-model";
import { DONE_SORT } from "./issues-table-view";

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
  const read = useQuery(options);
  const before = useQuery({ ...last.options, enabled: false });
  if (read.data !== undefined && hashKey(last.options.queryKey) !== hashKey(options.queryKey)) {
    setLast({ options, within });
  }
  const held = last.within === within && !read.isError ? before.data : undefined;
  return { read, shown: read.data ?? held };
}

function useStillListed(project: string, emptyAnswer: object | undefined): boolean {
  const client = useQueryClient();
  const [believed, setBelieved] = useState<object>();
  useEffect(() => {
    if (emptyAnswer === undefined) return;
    let waiting = true;
    const { queryKey } = projectsQuery();
    void readAfresh(client, queryKey).then((read) => {
      const listed = client.getQueryData(queryKey)?.some(({ key }) => key === project);
      if (waiting && read && listed === true) setBelieved(emptyAnswer);
    });
    return () => {
      waiting = false;
    };
  }, [client, emptyAnswer, project]);
  return emptyAnswer !== undefined && believed === emptyAnswer;
}

function useServedUntilRefused(error: Error | null): void {
  const client = useQueryClient();
  const refused = isInvalidQuery(error);
  useEffect(() => {
    if (refused) client.setQueryData(donePartsQuery().queryKey, "refused");
  }, [client, refused]);
}

function useNotReadable(error: Error | null, onNotReadable: (() => void) | undefined): void {
  const refused = isMissingOrForbidden(error);
  useLayoutEffect(() => {
    if (refused) onNotReadable?.();
  }, [onNotReadable, refused]);
}

export interface DoneIssues {
  readonly facts: FactsByKey;
  readonly factsServed: boolean;
  readonly read: ListingRead | undefined;
  readonly serverPage: { readonly rowCount: number } | undefined;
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
    onNotReadable: (() => void) | undefined;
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

  const { read: page, shown } = useLastShown(
    {
      ...donePageQuery(project, window, {
        limit: view.pageSize,
        offset: view.page * view.pageSize,
      }),
      enabled: paging,
    },
    within
  );
  const every = useQuery({ ...everyDoneIssueQuery(project, window), enabled: readsEvery });
  const [uncountedIn, setUncountedIn] = useState<string>();
  const uncounted =
    paging && (counting ? every.isError : uncountedIn === within && !every.isSuccess)
      ? within
      : undefined;
  if (uncounted !== uncountedIn) setUncountedIn(uncounted);
  const everyRow = useMemo(
    () => every.data && { items: every.data, total: every.data.length },
    [every.data]
  );
  const whole =
    !paging || (counting && everyRow !== undefined && everyRow.total > view.page * view.pageSize);
  const source = whole ? every : page;
  const wholeAnswer = readsEvery ? everyRow : undefined;
  const answer = whole ? wholeAnswer : shown;
  const failedCount =
    source === page && uncounted !== undefined && every.isError ? every : undefined;
  const error = paging || readsEvery ? (source.error ?? failedCount?.error ?? null) : null;
  useServedUntilRefused(error);
  useNotReadable(error, onNotReadable);

  const none = answer?.total === 0 ? answer : undefined;
  const listed = useStillListed(project, none);
  const known = answer !== undefined && (none === undefined || listed);
  const beyondTheLastPage = known && answer.items.length === 0 && answer.total > 0;
  const settled = impossible || (known && !beyondTheLastPage);
  const rows = useMemo(
    () => (answer?.items ?? []).filter(({ status }) => status === "done"),
    [answer]
  );
  const isError = error !== null && !isInvalidQuery(error);
  const { refetch } = source;
  const recount = failedCount?.refetch;
  const issues = useMemo(
    (): ListingRead => ({
      allIn: settled && whole,
      data: settled ? rows : undefined,
      isError,
      isPending: !settled && !isError,
      refetch: () => Promise.all([refetch(), recount?.()]),
      total: answer?.total,
    }),
    [answer, isError, recount, refetch, rows, settled, whole]
  );
  const rowCount = whole || !known ? undefined : answer.total;
  return {
    facts: useMemo(
      () => (paging && shown !== undefined ? factsOf(shown.items) : NO_FACTS),
      [paging, shown]
    ),
    factsServed: served,
    read: enabled ? issues : undefined,
    serverPage: rowCount === undefined ? undefined : { rowCount },
  };
}

export function usePlanFacts(
  project: string,
  { facts, factsServed }: Pick<DoneIssues, "facts" | "factsServed">,
  keys: readonly string[],
  onNotReadable: (() => void) | undefined
): { readonly facts: FactsByKey; readonly failed: boolean; readonly refetch: () => unknown } {
  const asked = factsServed ? keys.filter((key) => facts[key] === undefined).sort() : [];
  const { read, shown } = useLastShown(
    { ...planFactsQuery(project, asked), enabled: asked.length > 0 },
    project
  );
  useServedUntilRefused(read.error);
  useNotReadable(read.error, onNotReadable);
  return {
    facts: useMemo(() => ({ ...shown, ...facts }), [facts, shown]),
    failed: read.isError && !isInvalidQuery(read.error),
    refetch: read.refetch,
  };
}
