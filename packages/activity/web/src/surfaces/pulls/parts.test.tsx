import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import {
  type PullEvent,
  type PullRow,
  type PullsList,
  pullsCoverageSources,
} from "../../../../server/surfaces/pulls/contract";
import type { Selection } from "../../../../shared/contract";
import type { UnitSource } from "./coverage";
import pullsSurface from "./index";
import {
  Attention,
  BehindLine,
  BehindNote,
  BehindSince,
  CutoffLine,
  countText,
  edgeTone,
  eventTone,
  PullDecision,
  RecordNote,
  UnitCount,
  UtcTime,
} from "./parts";

const quiet: PullRow = {
  repo: "demo/pull-receipts",
  number: 7,
  title: "Example change",
  state: "open",
  decision: null,
  updatedAt: "2026-12-23T16:10:35.000Z",
  issues: ["DEMO-2"],
  counts: { reviews: 0, decisions: 0, attempts: 0, requests: 0, jobs: 0, unresolved: 0 },
  failedJobs: 0,
  changesRequested: 0,
  record: "loaded",
  behind: false,
};
const credited: PullRow = {
  ...quiet,
  number: 200,
  title: null,
  state: "unknown",
  updatedAt: null,
  counts: {
    reviews: null,
    decisions: null,
    attempts: null,
    requests: null,
    jobs: null,
    unresolved: null,
  },
  failedJobs: null,
  changesRequested: null,
  record: "none",
};
const none: ReadonlySet<UnitSource> = new Set();

function markup(element: ReactElement) {
  return renderToStaticMarkup(element);
}

function text(element: ReactElement) {
  return markup(element).replace(/<[^>]+>/g, "");
}

test("a count with no record is never a number, and a known zero is 0", () => {
  expect(countText(null)).not.toMatch(/\d/);
  expect(countText(0)).toBe("0");
  expect(text(<UnitCount unit="jobs" value={null} />)).not.toMatch(/\d/);
  expect(markup(<UnitCount unit="jobs" value={null} />)).toContain('data-count="unknown"');
  expect(text(<UnitCount unit="jobs" value={0} />)).toBe("0");
  expect(markup(<UnitCount unit="jobs" value={0} />)).toContain('data-count="0"');
});

test.each([
  ["change requests", { changesRequested: null }],
  ["failed jobs", { failedJobs: null }],
  ["unstarted requests", { counts: { ...quiet.counts, requests: null } }],
] as const)(
  "a quiet pull request whose %s are unknown is not shown as having none",
  (_, change) => {
    const row = <Attention pull={{ ...quiet, ...change }} absent={none} />;
    expect(markup(row)).toContain('data-count="unknown"');
    expect(text(row)).not.toBe(text(<Attention pull={quiet} absent={none} />));
  }
);

test("unresolved records are not a finding of the row", () => {
  const row = (
    <Attention pull={{ ...quiet, counts: { ...quiet.counts, unresolved: 27 } }} absent={none} />
  );
  expect(markup(row)).not.toContain("data-signal");
  expect(markup(row)).toContain("data-quiet");
});

test("a signal whose source has no record in the selection does not make the row unknown", () => {
  const pull = { ...quiet, changesRequested: null };
  const row = markup(<Attention pull={pull} absent={new Set(["reviews"] as const)} />);
  expect(row).not.toContain('data-count="unknown"');
  expect(row).toContain("data-quiet");
});

test("a row says whether its GitHub records are loaded, from its record field alone", () => {
  expect(markup(<RecordNote record={quiet.record} />)).toBe("");
  expect(markup(<RecordNote record={{ ...quiet, title: null }.record} />)).toBe("");
  const missing = <RecordNote record={credited.record} />;
  const notLoaded = <RecordNote record={{ ...credited, record: "not_loaded" as const }.record} />;
  expect(markup(missing)).toContain('data-record="none"');
  expect(markup(notLoaded)).toContain('data-record="not_loaded"');
  expect(text(notLoaded)).not.toBe("");
  expect(text(notLoaded)).not.toBe(text(missing));
});

function event(kind: PullEvent["kind"], outcome: string, finding: boolean): PullEvent {
  return {
    id: `${kind}:1`,
    kind,
    label: "Example",
    outcome,
    at: kind === "queue" ? null : "2026-12-23T16:10:35.000Z",
    receivedAt: "2026-12-23T21:01:00.000Z",
    revision: null,
    url: null,
    runId: null,
    attempt: null,
    finding,
  };
}

test.each([
  ["a dequeue that holds nothing", event("queue", "dequeued", false), undefined],
  [
    "an auto-merge disable that holds the pull request",
    event("queue", "auto_merge_disabled", true),
    "danger",
  ],
  ["a change request", event("decision", "changes_requested", true), "attention"],
  ["a failed job", event("job", "failure", true), "danger"],
  ["a failure the server does not call a finding", event("job", "failure", false), undefined],
  ["an approval", event("decision", "approved", false), "success"],
] as const)("%s takes its warning colour from the finding flag", (_, record, tone) => {
  expect(eventTone(record)).toBe(tone);
});

test.each([
  ["open", 1, 0, "danger"],
  ["draft", 0, 1, "attention"],
  ["merged", 1, 1, undefined],
  ["closed", 1, 0, undefined],
  ["open", 0, 0, undefined],
] as const)(
  "a %s pull request with %d failed jobs and %d change requests gets its edge colour",
  (state, failedJobs, changesRequested, tone) => {
    expect(edgeTone({ ...quiet, state, failedJobs, changesRequested })).toBe(tone);
  }
);

test("a dismissal as the newest decision and no review at all read unknown, apart from reviews with no decision", () => {
  const dismissed = <PullDecision pull={{ decision: "unknown", changesRequested: 1 }} />;
  const unreviewed = <PullDecision pull={{ decision: null, changesRequested: null }} />;
  const undecided = <PullDecision pull={{ decision: null, changesRequested: 0 }} />;
  expect(markup(dismissed)).toContain('data-decision="unknown"');
  expect(markup(unreviewed)).toContain('data-decision="unknown"');
  expect(markup(undecided)).toContain('data-decision="none"');
  expect(text(dismissed)).toBe(text(unreviewed));
  expect(text(dismissed)).not.toBe(text(undecided));
  expect(markup(<PullDecision pull={{ decision: "approved", changesRequested: 0 }} />)).toContain(
    'data-decision="approved"'
  );
});

test("a time shows the minute, and its title keeps the full time", () => {
  const time = markup(<UtcTime value="2026-12-23T16:10:39.827Z" />);
  expect(text(<UtcTime value="2026-12-23T16:10:39.827Z" />)).not.toContain("16:10:39");
  expect(text(<UtcTime value="2026-12-23T16:10:39.827Z" />)).toContain("16:10");
  expect(time).toMatch(/title="[^"]*16:10:39\.827/);
});

test("an earlier cutoff is named to the minute, and the latest cutoff names nothing", () => {
  const line = <CutoffLine cutoff="2026-12-23T16:10:39.826Z" />;
  expect(text(line)).toBe("Cutoff at 23 December, 16:10 UTC");
  expect(markup(line)).toMatch(/title="[^"]*16:10:39\.826/);
  expect(markup(<CutoffLine cutoff={undefined} />)).toBe("");
});

test("pull requests behind name their count and the minute of the earliest change", () => {
  const many = <BehindLine behind={{ count: 12, since: "2026-12-25T14:05:33.120Z" }} />;
  expect(text(many)).toBe("12 pull requests changed since 14:05 UTC and are updated soon.");
  expect(markup(many)).toContain('data-behind="12"');
  expect(markup(many)).toMatch(/title="[^"]*14:05:33\.120/);
  expect(text(<BehindLine behind={{ count: 1, since: "2026-12-25T14:05:00.000Z" }} />)).toBe(
    "1 pull request changed since 14:05 UTC and is updated soon."
  );
  expect(markup(<BehindLine behind={null} />)).toBe("");
});

test("a behind row says its counts are older than its last change, from its own flag", () => {
  const behind = <BehindNote behind={{ ...quiet, behind: true }.behind} />;
  expect(markup(<BehindNote behind={quiet.behind} />)).toBe("");
  expect(markup(<BehindNote behind={credited.behind} />)).toBe("");
  expect(markup(behind)).toContain("data-row-behind");
  expect(text(behind)).toBe("Counts are older than its last change");
});

test("an opened behind pull request names the minute of its change", () => {
  const header = <BehindSince since="2026-12-25T14:05:33.120Z" />;
  expect(text(header)).toBe("Changed since 14:05 UTC, updated soon");
  expect(markup(header)).toMatch(/title="[^"]*14:05:33\.120/);
  expect(markup(header)).toContain('data-behind-since="2026-12-25T14:05:33.120Z"');
});

test("Pulls places issue-tree gaps by the results and explains unavailable credit in an empty list", () => {
  const window = { from: "2026-12-23T00:00:00.000Z", to: "2026-12-24T00:00:00.000Z" };
  const selection: Selection = { scope: { kind: "all" }, window };
  const authoritativeRows = [quiet];
  const detail = "Credit coverage is unavailable for the saved source.";
  const scopeDetail = "The source did not authorize a complete tree for this selection.";

  function renderList(rows: PullRow[], treeState: "complete" | "partial" | "unknown") {
    const client = new QueryClient();
    const page: PullsList = {
      receipt: {
        scope: selection.scope,
        window,
        label: "All projects",
        generation: "pulls-fixture",
        publishedAt: window.to,
        refreshError: null,
        coverage: [
          {
            source: pullsCoverageSources.credit,
            host: null,
            through: null,
            state: rows.length === 0 ? "unknown" : "partial",
            detail,
          },
          {
            source: "issue tree",
            host: null,
            through: window.to,
            state: treeState,
            detail: treeState === "complete" ? null : scopeDetail,
          },
        ],
      },
      rows,
      total: rows.length,
      observedAt: window.to,
      behind: null,
      next: null,
    };
    client.setQueryData(["/api/pulls", selection, { sort: "reviews", order: "desc" }], {
      pages: [page],
      pageParams: [null],
    });
    return markup(
      <QueryClientProvider client={client}>
        <pullsSurface.Component
          selection={selection}
          setSelection={() => {}}
          onWindowRead={() => {}}
          queryParameters={new URLSearchParams()}
          setQueryParameters={() => {}}
          ask={() => {}}
        />
      </QueryClientProvider>
    );
  }

  const full = renderList(authoritativeRows, "complete");
  const omitted = renderList(
    authoritativeRows.filter(({ number }) => number !== 7),
    "unknown"
  );
  const partial = renderList(authoritativeRows, "partial");
  expect(full).toContain('data-total="1"');
  expect(full).toContain("<table");
  expect(full).not.toContain(scopeDetail);
  const resultCopy = (html: string) =>
    html.split('id="pulls-list-title"')[1]?.split("</table>")[0] ?? expect.unreachable();
  for (const incomplete of [omitted, partial])
    expect(resultCopy(incomplete)).toContain(scopeDetail);
  const list = omitted.split('id="pulls-list-title"')[1] ?? expect.unreachable();
  expect(list.replace(/<[^>]+>/g, "")).not.toMatch(/\b(?:0|no) pull requests\b/i);
  const empty = /<section\b[^>]*data-empty="scope"[^>]*>(.*?)<\/section>/s.exec(list)?.[1];
  expect(empty).toContain(detail);
});
