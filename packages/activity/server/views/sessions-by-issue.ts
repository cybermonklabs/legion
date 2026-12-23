import type { TimeWindow } from "../../shared/types";
import { wireJson } from "../../shared/wire-time";
import { resolveWindow } from "../api-input";
import type { Route } from "../routes";
import { readPulls } from "./status-since";

const [sessionTies, summary] = await Promise.all([
  Bun.file(new URL("../sql/timeline/sessions.sql", import.meta.url)).text(),
  Bun.file(new URL("../sql/sessions-by-issue/summary.sql", import.meta.url)).text(),
]);
const sql = summary.replace("/* TIMELINE_SESSION_TIES */", () => sessionTies);

interface IssueActivity {
  issue: string;
  sessions: number;
  latestActivity: number | null;
}

export interface SessionsByIssueResponse {
  root: string;
  relatedRoots: string[];
  window: TimeWindow;
  readAt: number;
  issues: (IssueActivity & {
    title: string;
    pullRequests: { repo: string; number: number; state: string; link: string }[];
  })[];
}

export const sessionsByIssueRoute: Route = {
  method: "GET",
  path: "/api/sessions-by-issue",
  async handle({ request, url, store, tree }) {
    const window = resolveWindow(
      {
        from: url.searchParams.get("from") ?? undefined,
        to: url.searchParams.get("to") ?? undefined,
      },
      7
    );
    const scope = await tree(store, url.searchParams, request.signal);
    const keys = scope.nodes.map(({ key }) => key);
    const projects = [...new Set(keys.map((key) => key.split("-")[0] ?? ""))];
    const rows = await store.query<IssueActivity>(
      "sessions-by-issue.summary",
      sql,
      { ...window, keys, projects },
      {
        limit: 2001,
        signal: request.signal,
      }
    );
    const counts = new Map(rows.map((row) => [row.issue, row]));
    const pulls = await readPulls(store, keys, Date.parse(window.to), request.signal);
    const byIssue = new Map<string, SessionsByIssueResponse["issues"][number]["pullRequests"]>();
    for (const { current_issue, repo, number, state } of pulls) {
      const links = byIssue.get(current_issue) ?? [];
      links.push({ repo, number, state, link: `https://github.com/${repo}/pull/${number}` });
      byIssue.set(current_issue, links);
    }
    const issues = scope.nodes
      .map(({ key, title }) => {
        const row = counts.get(key);
        return {
          issue: key,
          title,
          sessions: Number(row?.sessions ?? 0),
          latestActivity: row?.latestActivity == null ? null : Number(row.latestActivity),
          pullRequests: byIssue.get(key) ?? [],
        };
      })
      .sort((a, b) => b.sessions - a.sessions || a.issue.localeCompare(b.issue));
    return wireJson("/api/sessions-by-issue", {
      root: scope.root,
      relatedRoots: scope.relatedRoots,
      window,
      readAt: Date.now(),
      issues,
    } satisfies SessionsByIssueResponse);
  },
};
