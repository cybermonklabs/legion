import { z } from "zod";
import { RequestError, type Route } from "../routes";
import { comparableGaps, type RoundGap, type RoundReceipt } from "./rounds-model";
import { type PullRecord, readPulls } from "./status-since";

const roundsSql = await Bun.file(new URL("../sql/rounds/rounds.sql", import.meta.url)).text();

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
  selected: PullRounds | null;
}

const windowParams = z.object({
  from: z.iso.datetime({ offset: true }),
  to: z.iso.datetime({ offset: true }),
});

export const roundsRoute: Route = {
  method: "GET",
  path: "/api/rounds",
  async handle({ request, url, store, tree }) {
    const now = Date.now();
    const input = windowParams.safeParse({
      from: url.searchParams.get("from") ?? new Date(now - 86_400_000).toISOString(),
      to: url.searchParams.get("to") ?? new Date(now).toISOString(),
    });
    if (!input.success)
      throw new RequestError(400, "Use ISO dates and times for the rounds window.");
    const from = Date.parse(input.data.from);
    const to = Date.parse(input.data.to);
    if (to <= from || to - from > 31 * 86_400_000)
      throw new RequestError(400, "Choose a rounds window of at most 31 days.");
    const requested = url.searchParams.get("pull");
    if (requested && !/^[\w.-]+\/[\w.-]+\/[1-9]\d*$/.test(requested))
      throw new RequestError(400, "Use pull=owner/repo/number to choose a pull request.");
    const scope = await tree(store, url.searchParams, request.signal);
    const keys = scope.nodes.map(({ key }) => key);
    const scopeKeys = new Set(keys);
    const allTime = url.searchParams.get("allTime") === "1";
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
    if (!pull && pulls.length > 1) {
      const [latest] = await store.query<Pick<RoundReceipt, "repo" | "number">>(
        "rounds/latest",
        roundsSql,
        {
          fromMs: 0,
          toMs: to,
          repos: pulls.map((p) => p.repo),
          numbers: pulls.map((p) => p.number),
          limit: 1,
        },
        { limit: 1, signal: request.signal }
      );
      if (latest)
        pull = pulls.find((p) => p.repo === latest.repo && p.number === Number(latest.number));
    }
    pull ??= pulls[0];
    const events = pull
      ? await store.query<RoundReceipt>(
          "rounds/rounds",
          roundsSql,
          {
            fromMs: allTime ? 0 : from,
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
    return Response.json({
      readAt: Date.now(),
      allTime,
      from: allTime ? (rounds[0]?.at ?? from) : from,
      to:
        allTime && rounds.length > 0
          ? Math.max((rounds[0]?.at ?? from) + 60_000, rounds.at(-1)?.at ?? to)
          : to,
      pulls,
      selected: pull ? { pull, rounds, gaps: comparableGaps(rounds) } : null,
    } satisfies RoundsResponse);
  },
};
