import { expect, test } from "bun:test";
import type { ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { PullRow } from "../../../../server/surfaces/pulls/contract";
import type { UnitSource } from "./coverage";
import {
  Attention,
  countText,
  edgeTone,
  hasGitHubRecord,
  PullDecision,
  UnitCount,
  UtcTime,
} from "./parts";

const quiet: PullRow = {
  repo: "demo/pull-receipts",
  number: 7,
  title: "Example change",
  state: "open",
  decision: null,
  updatedAt: "2026-12-23T16:10:15.000Z",
  issues: ["DEMO-2"],
  counts: { reviews: 0, decisions: 0, attempts: 0, requests: 0, jobs: 0, unresolved: 0 },
  failedJobs: 0,
  changesRequested: 0,
};
const unrecorded: PullRow = {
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

test("only a pull request with no GitHub-derived value has no GitHub record", () => {
  expect(hasGitHubRecord(unrecorded)).toBe(false);
  expect(hasGitHubRecord({ ...unrecorded, state: "merged" })).toBe(false);
  expect(hasGitHubRecord({ ...unrecorded, title: "Example change" })).toBe(true);
  expect(hasGitHubRecord({ ...unrecorded, counts: { ...unrecorded.counts, jobs: 0 } })).toBe(true);
  expect(hasGitHubRecord(quiet)).toBe(true);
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
  const time = markup(<UtcTime value="2026-12-23T16:10:19.827Z" />);
  expect(text(<UtcTime value="2026-12-23T16:10:19.827Z" />)).not.toContain("16:10:19");
  expect(text(<UtcTime value="2026-12-23T16:10:19.827Z" />)).toContain("16:10");
  expect(time).toMatch(/title="[^"]*16:10:19\.827/);
});
