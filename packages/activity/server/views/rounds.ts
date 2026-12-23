import { wireJson } from "../../shared/wire-time";
import { resolveWindow } from "../api-input";
import { RequestError, type Route } from "../routes";
import { comparableGaps, type RoundGap, type RoundReceipt } from "./rounds-model";
import { type PullRecord, readPulls } from "./status-since";

const roundsSql = await Bun.file(new URL("../sql/rounds/rounds.sql", import.meta.url)).text();
const coverageSql = await Bun.file(new URL("../sql/rounds/coverage.sql", import.meta.url)).text();

export interface PullRounds {
  pull: PullRecord;
  rounds: RoundReceipt[];
  gaps: RoundGap[];
}

export interface RoundsResponse {
  readAt: number;
  from: number;
  to: number;
  allTime: boolean;
  pulls: PullRecord[];
  scopeHasRounds: boolean;
  coverage: { repository: string; reviewReceipts: boolean; checkReceipts: boolean } | null;
  selected: PullRounds | null;
}

export const roundsRoute: Route = {
  method: "GET",
  path: "/api/rounds",
  async handle({ request, url, store, tree }) {
    const window = resolveWindow(
      {
        from: url.searchParams.get("from") ?? undefined,
        to: url.searchParams.get("to") ?? undefined,
      },
      31
    );
    const from = Date.parse(window.from);
    const to = Date.parse(window.to);
    const requested = url.searchParams.get("pull");
    if (requested && !/^[\w.-]+\/[\w.-]+\/[1-9]\d*$/.test(requested))
      throw new RequestError(400, "Use pull=owner/repo/number to choose a pull request.");
    const scope = await tree(store, url.searchParams, request.signal);
    const keys = scope.nodes.map(({ key }) => key);
    const scopeKeys = new Set(keys);
    const allTime = url.searchParams.get("allTime") === "1";
    const fromMs = allTime ? 0 : from;
    const pulls = (await readPulls(store, keys, to, request.signal))
      .filter((p) => scopeKeys.has(p.current_issue))
      .sort(
        (a, b) =>
          Number(a.draft) - Number(b.draft) ||
          Number(b.state === "open") - Number(a.state === "open") ||
          (b.recorded_at_ms ?? 0) - (a.recorded_at_ms ?? 0)
      );
    let pull = requested ? pulls.find((p) => `${p.repo}/${p.number}` === requested) : undefined;
    if (requested && !pull)
      throw new RequestError(404, "The selected pull request has no recorded credit in this tree.");
    let scopeHasRounds: boolean | undefined;
    async function latestRound() {
      const [latest] = await store.query<Pick<RoundReceipt, "repo" | "number">>(
        "rounds/latest",
        roundsSql,
        {
          fromMs,
          toMs: to,
          repos: pulls.map((p) => p.repo),
          numbers: pulls.map((p) => p.number),
          limit: 1,
        },
        { limit: 1, signal: request.signal }
      );
      return latest;
    }
    if (!pull && pulls.length > 1) {
      const latest = await latestRound();
      scopeHasRounds = latest !== undefined;
      if (latest)
        pull = pulls.find((p) => p.repo === latest.repo && p.number === Number(latest.number));
    }
    pull ??= pulls[0];
    const events =
      pull && scopeHasRounds !== false
        ? await store.query<RoundReceipt>(
            "rounds/rounds",
            roundsSql,
            {
              fromMs,
              toMs: to,
              repos: [pull.repo],
              numbers: [pull.number],
              limit: 5001,
            },
            { limit: 5001, signal: request.signal }
          )
        : [];
    if (events.length > 5000)
      throw new RequestError(
        422,
        allTime
          ? "This pull request has more than 5,000 rounds. Choose a shorter window."
          : "This pull request has more than 5,000 rounds in this window. Choose a shorter window."
      );
    const rounds = events.map((event) => ({
      ...event,
      number: Number(event.number),
      at: Number(event.at),
      started_at_ms: event.started_at_ms == null ? null : Number(event.started_at_ms),
      ended_at_ms: event.ended_at_ms == null ? null : Number(event.ended_at_ms),
    }));
    if (rounds.length > 0) scopeHasRounds = true;
    if (scopeHasRounds === undefined) {
      scopeHasRounds = pulls.length > 1 && (await latestRound()) !== undefined;
    }
    const provider =
      pull && rounds.length === 0
        ? (
            await store.query<{ reviewReceipts: number; checkReceipts: number }>(
              "rounds/coverage",
              coverageSql,
              { repo: pull.repo, fromMs, toMs: to },
              { limit: 1, signal: request.signal }
            )
          )[0]
        : undefined;
    const coverage =
      pull && provider
        ? {
            repository: pull.repo,
            reviewReceipts: Boolean(provider.reviewReceipts),
            checkReceipts: Boolean(provider.checkReceipts),
          }
        : null;
    return wireJson("/api/rounds", {
      readAt: Date.now(),
      allTime,
      from: fromMs,
      to,
      scopeHasRounds,
      coverage,
      pulls,
      selected: pull ? { pull, rounds, gaps: comparableGaps(rounds) } : null,
    } satisfies RoundsResponse);
  },
};
