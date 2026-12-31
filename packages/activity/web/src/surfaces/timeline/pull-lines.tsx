import { Button } from "@legion/design/ui";
import { type ReactNode, useId } from "react";
import {
  type PullLine,
  pullLinesPath,
  pullLinesSchema,
} from "../../../../server/surfaces/timeline/pull-lines-contract";
import type { Receipt, Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { useActivityPages } from "../../pages";
import { LoadError } from "../../receipt";
import { stamp } from "./present";

/** The issue or the session whose pull requests the section lists. */
export type PullLinesTarget = { issue: string } | { session: string };

const stateWords: Record<NonNullable<PullLine["state"]>, string> = {
  open: "Open",
  draft: "Draft",
  merged: "Merged",
  closed: "Closed",
};

function Reason({ field, children }: { field: string; children: string | null }) {
  return children === null ? null : (
    <span className="block text-text-muted" data-reason={field}>
      {children}
    </span>
  );
}

function CheckList({ checks }: { checks: PullLine["checks"]["failing"] }) {
  return checks.map((check, index) => (
    <span key={`${check.name}-${index}`}>
      {index > 0 && ", "}
      {check.href ? (
        <a className="text-link" href={check.href}>
          {check.name}
        </a>
      ) : (
        check.name
      )}
      {check.outcome && check.outcome !== "failure" && ` (${check.outcome.replaceAll("_", " ")})`}
    </span>
  ));
}

function checksText({ verdict, since, failing, running }: PullLine["checks"]): ReactNode {
  const from = since === null ? "" : ` since ${stamp(since)} UTC`;
  switch (verdict) {
    case "failing":
      return (
        <>
          Failing{from}: <CheckList checks={failing} />
        </>
      );
    case "running":
      return (
        <>
          Running{from}: <CheckList checks={running} />
        </>
      );
    case "passing":
      return `Passing${from}`;
    case "none":
      return "None recorded";
  }
}

function approvalText({ verdict, by, at, commit, href }: PullLine["approval"]): ReactNode {
  const when = at === null ? "" : ` at ${stamp(at)} UTC`;
  const who = by ?? "A reviewer";
  const review = (text: string) =>
    href ? (
      <a className="text-link" href={href}>
        {text}
      </a>
    ) : (
      text
    );
  switch (verdict) {
    case "approved":
      return review(`Approved by ${who}${when}`);
    case "approved_older":
      return (
        <>
          None on this head. {review(`${who} approved an older commit`)}
          {commit && (
            <>
              {" "}
              <code>{commit}</code>
            </>
          )}
          {when}.
        </>
      );
    case "changes_requested":
      return review(`Changes requested by ${who}${when}`);
    case "none":
      return "None on this head";
  }
}

function queueText({ state, action, detail, recordedAt }: PullLine["queue"]): string {
  const recorded = recordedAt === null ? "" : ` Record received ${stamp(recordedAt)} UTC.`;
  const because = detail ? ` (${detail.replaceAll("_", " ").toLowerCase()})` : "";
  switch (state) {
    case "waiting":
      return `Waiting in the queue.${recorded}`;
    case "auto_merge":
      return `Not in the queue yet: auto-merge is on.${recorded}`;
    case "no_record":
      return "No queue record";
    case "not_waiting":
      return action === "dequeued"
        ? `Not waiting: removed from the queue${because}.${recorded}`
        : action === "auto_merge_disabled"
          ? `Not waiting: auto-merge turned off${because}.${recorded}`
          : "Not waiting";
  }
}

function Field({
  name,
  label,
  reasons,
  children,
}: {
  name: string;
  label: string;
  reasons: (string | null)[];
  children: ReactNode;
}) {
  return (
    <div className="grid grid-cols-[6.5rem_minmax(0,1fr)] gap-x-2" data-field={name}>
      <dt className="text-text-muted">{label}</dt>
      <dd>
        <span data-value={name}>{children}</span>
        {reasons
          .filter((reason) => reason !== null)
          .map((reason) => (
            <Reason key={reason} field={name}>
              {reason}
            </Reason>
          ))}
      </dd>
    </div>
  );
}

function PullLineItem({ line, session }: { line: PullLine; session: boolean }) {
  return (
    <li className="grid gap-1 py-2 text-xs wrap-anywhere" data-pull={`${line.repo}#${line.number}`}>
      <p className="text-sm">
        <a className="text-link font-semibold" href={line.href}>
          #{line.number}
          {line.title && ` ${line.title}`}
        </a>
      </p>
      <Reason field="title">{line.titleReason}</Reason>
      <p className="text-text-muted">
        {line.repo}
        {session && line.issues.length > 0 && ` · credited to ${line.issues.join(", ")}`}
      </p>
      <dl className="grid gap-1">
        <Field name="state" label="State" reasons={[line.stateReason]}>
          {line.state === null ? "Not recorded" : stateWords[line.state]}
        </Field>
        <Field name="head" label="Head" reasons={[line.headReason]}>
          {line.head === null ? (
            "Not recorded"
          ) : (
            <a className="text-link" href={line.head.href} title={line.head.sha}>
              <code>{line.head.short}</code>
            </a>
          )}
        </Field>
        <Field name="checks" label="Checks on head" reasons={[line.checks.reason]}>
          {checksText(line.checks)}
        </Field>
        <Field name="approval" label="Approval on head" reasons={[line.approval.reason]}>
          {approvalText(line.approval)}
        </Field>
        <Field
          name="queue"
          label="GitHub merge queue"
          reasons={[
            line.queue.state === "waiting" ? line.queue.sinceReason : null,
            line.queue.reason,
          ]}
        >
          {queueText(line.queue)}
        </Field>
      </dl>
      <Reason field="line">{line.reason}</Reason>
    </li>
  );
}

/** One line per pull request of an issue, or of the issues a session claimed. */
export function PullLines({
  target,
  selection,
  receipt,
  reload,
}: {
  target: PullLinesTarget;
  selection: Selection;
  receipt: Receipt;
  reload: () => void;
}) {
  const headingId = useId();
  const query = useActivityPages(
    pullLinesPath,
    pullLinesSchema,
    selection,
    { ...target, generation: receipt.generation },
    (page) => page
  );
  const stale = isStaleGeneration(query.error);
  const pages = stale ? [] : (query.data?.pages ?? []);
  const first = pages[0];
  const rows = pages.flatMap((page) => page.rows);
  const claims = first?.target.kind === "session" ? first.target.claims : [];
  return (
    <section aria-labelledby={headingId} className="mt-4 grid gap-2" data-pull-lines="">
      <h3 id={headingId} className="text-sm font-semibold">
        Pull requests
      </h3>
      {first && (
        <div className="grid gap-1 text-xs text-text-muted wrap-anywhere">
          <p data-rule="">
            {first.rule} As of {stamp(first.observedAt)} UTC.
          </p>
          {claims.length > 0 && (
            <p data-claims="">
              Claimed: {claims.map(({ issue, at }) => `${issue} (${stamp(at)} UTC)`).join(", ")}.
            </p>
          )}
          {first.notes.map((note) => (
            <p key={note} data-note="">
              {note}
            </p>
          ))}
        </div>
      )}
      {query.isPending && (
        <p role="status" className="text-xs text-text-muted">
          Loading pull requests…
        </p>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={
            stale
              ? reload
              : () => void (query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {first && rows.length === 0 && (
        <p className="text-xs text-text-muted" data-empty="pulls">
          No pull request is in these records.
        </p>
      )}
      {rows.length > 0 && (
        <ul className="divide-y divide-border">
          {rows.map((line) => (
            <PullLineItem
              key={`${line.repo}#${line.number}`}
              line={line}
              session={first?.target.kind === "session"}
            />
          ))}
        </ul>
      )}
      {query.hasNextPage && !query.isFetchNextPageError && (
        <Button
          variant="secondary-compact"
          pending={query.isFetchingNextPage}
          onClick={() => void query.fetchNextPage()}
        >
          Load more pull requests
        </Button>
      )}
    </section>
  );
}
