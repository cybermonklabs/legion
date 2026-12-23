import type { TimeWindow } from "../../shared/types";
import { wireJson } from "../../shared/wire-time";
import { resolveWindow } from "../api-input";
import { RequestError, type Route } from "../routes";
import { StoreReadError } from "../store";
import {
  type HostCoverageRow,
  isComplete,
  type SessionTimeRow,
  type SplitRow,
  summarizeTime,
  type TimeSummary,
} from "./time-model";

const [scopeSql, coverageSql, splitSql, probeSql, sessionSql, recheckSql] = await Promise.all([
  Bun.file(new URL("../sql/time/scope.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/time/coverage.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/time/split.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/time/split-probe.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/time/session.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/time/recheck.sql", import.meta.url)).text(),
]);
const rowLimit = 20_000;

interface TimeReadFailure {
  stage: "store";
  operation: string;
  detail: string | null;
}
export interface TimeResponse extends TimeSummary {
  window: TimeWindow;
  readAt: number;
  splitError: TimeReadFailure | null;
  sessionError: TimeReadFailure | null;
}

export const timeRoute: Route = {
  method: "GET",
  path: "/api/time",
  async handle({ request, url, store, tree }) {
    const signal = request.signal;
    const window = resolveWindow(
      {
        from: url.searchParams.get("from") ?? undefined,
        to: url.searchParams.get("to") ?? undefined,
      },
      7
    );
    const selected = await tree(store, url.searchParams, signal);
    const params = { ...window, keys: selected.nodes.map(({ key }) => key) };
    let coverageRows = await store.query<HostCoverageRow>(
      "time.coverage",
      `${scopeSql}\n${coverageSql}`,
      params,
      { limit: 1001, signal }
    );
    if (coverageRows.length > 1000)
      throw new RequestError(422, "Too many hosts match. Choose a smaller tree or time window.");
    const hosts = coverageRows.filter(isComplete).map(({ host }) => host);
    const qualified = { ...params, hosts };
    let splitError: TimeReadFailure | null = null;
    let sessionError: TimeReadFailure | null = null;
    let split: SplitRow[] = [];
    let sessions: SessionTimeRow[] = [];
    try {
      if (hosts.length) {
        split = await store.query<SplitRow>("time.split", `${scopeSql}\n${splitSql}`, qualified, {
          limit: rowLimit + 1,
          signal,
        });
        if (split.length > rowLimit)
          throw new RequestError(
            422,
            "Too many time rows match. Choose a shorter window or smaller tree."
          );
      } else {
        await store.query("time.split-probe", probeSql, window, { limit: 1, signal });
      }
    } catch (error) {
      if (!(error instanceof StoreReadError) || signal.aborted) throw error;
      splitError = {
        stage: "store",
        operation: error.operation ?? "time.split",
        detail: error.detail ?? null,
      };
    }
    if (splitError && hosts.length) {
      try {
        sessions = await store.query<SessionTimeRow>(
          "time.session",
          `${scopeSql}\n${sessionSql}`,
          qualified,
          { limit: rowLimit + 1, signal }
        );
        if (sessions.length > rowLimit)
          throw new RequestError(
            422,
            "Too many session time rows match. Choose a shorter window or smaller tree."
          );
      } catch (error) {
        if (!(error instanceof StoreReadError) || signal.aborted) throw error;
        sessionError = {
          stage: "store",
          operation: error.operation ?? "time.session",
          detail: error.detail ?? null,
        };
      }
    }
    if (hosts.length) {
      const recheck = await store.query<Omit<HostCoverageRow, "sessions">>(
        "time.recheck",
        recheckSql,
        { hosts },
        { limit: 1001, signal }
      );
      const newest = new Map(recheck.map((row) => [row.host, row]));
      coverageRows = coverageRows.map((row) => {
        if (!isComplete(row)) return row;
        const fresh = newest.get(row.host);
        return { ...row, pending: fresh?.pending ?? null, hasCut: fresh?.hasCut ?? 0 };
      });
    }
    return wireJson("/api/time", {
      window,
      readAt: Date.now(),
      splitError,
      sessionError,
      ...summarizeTime(coverageRows, split, sessions),
    } satisfies TimeResponse);
  },
};
