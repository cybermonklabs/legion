import { Count, Icon, IconButton, Tooltip } from "@legion/design/ui";
import { createContext, type ReactNode, useContext } from "react";

export const recordLinkStyle =
  "font-medium text-accent underline decoration-transparent underline-offset-2 hover:decoration-current";
const day = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", timeZone: "UTC" });
const clock = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});

export function ViewHeading({
  question,
  readAt,
  id,
}: {
  question: string;
  readAt?: string | number | null;
  id?: string;
}) {
  const at = typeof readAt === "string" ? Date.parse(readAt) : readAt;
  return (
    <header className="mb-3 flex min-h-9 w-full shrink-0 flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
      <h1 id={id} className="text-xl font-semibold tracking-tight sm:text-2xl">
        {question}
      </h1>
      <p className="text-xs text-text-muted">
        {at != null && Number.isFinite(at) ? (
          <time dateTime={new Date(at).toISOString()}>
            Read {day.format(at)}, {clock.format(at)} UTC
          </time>
        ) : (
          "Not read yet"
        )}
      </p>
    </header>
  );
}

export function Metric({ value, label }: { value: number; label: string }) {
  return (
    <span className="inline-flex min-w-0 items-baseline gap-1.5 text-sm text-text-muted">
      <Count value={value} attention /> <span className="min-w-0">{label}</span>
    </span>
  );
}

export const DiscoveryScopeContext = createContext<"tree" | "all">("tree");
export function useDiscoveryScope() {
  return useContext(DiscoveryScopeContext);
}

interface RecordTarget {
  issue?: string;
  session?: { id: string; host?: string; issue?: string };
  pull?: { repo: string; number: number | string };
}

function scope(issue?: string) {
  if (issue) {
    const hours = new URLSearchParams(globalThis.location?.search).get("hours");
    const params = new URLSearchParams({ root: issue, related: "" });
    if (hours) params.set("hours", hours);
    return params;
  }
  const current = new URLSearchParams(globalThis.location?.search);
  const params = new URLSearchParams();
  for (const field of ["root", "related", "hours"]) {
    const value = current.get(field);
    if (value !== null) params.set(field, value);
  }
  return params;
}

export function recordHref({ issue, session, pull }: RecordTarget) {
  const params = scope(issue ?? session?.issue);
  if (pull) {
    params.set("pull", `${pull.repo}/${pull.number}`);
    params.set("allTime", "1");
    return `/rounds?${params}`;
  }
  if (issue) params.set("focus", issue);
  if (session) {
    params.set("session", session.id);
    if (session.host) params.set("host", session.host);
  }
  return `/timeline?${params}`;
}

export function AskAbout({ issue, session, pull }: RecordTarget) {
  const params = scope(issue ?? session?.issue);
  const subject = session
    ? `agent session ${session.id}${session.host ? ` on ${session.host}` : ""}`
    : pull
      ? `pull request ${pull.repo}#${pull.number}`
      : (issue ?? "this issue tree");
  params.set("question", `What happened on ${subject}?`);
  return (
    <span className="activity-ask-action inline-flex">
      <Tooltip label="Ask about this">
        <IconButton
          label={`Ask about ${subject}`}
          icon="question"
          onClick={() => globalThis.location.assign(`/ask?${params}`)}
        />
      </Tooltip>
    </span>
  );
}

export function ExternalRecordLink({ href }: { href: string }) {
  return (
    <a
      href={href}
      aria-label="Open source record in a new tab"
      title="Open source record"
      target="_blank"
      rel="noreferrer"
      className="inline-flex shrink-0 items-center px-1 text-text-muted hover:text-accent"
    >
      <Icon name="external-link" />
    </a>
  );
}

export function RecordLink({
  children,
  external,
  ask,
  ...target
}: RecordTarget & { children: ReactNode; external?: string; ask?: boolean }) {
  return (
    <span className="inline-flex min-w-0 max-w-full flex-wrap items-baseline gap-x-1">
      <span className="inline-flex min-w-0 max-w-full items-baseline gap-x-1">
        <a className={`${recordLinkStyle} min-w-0 wrap-anywhere`} href={recordHref(target)}>
          {children}
        </a>
        {external && <ExternalRecordLink href={external} />}
      </span>
      {ask && <AskAbout {...target} />}
    </span>
  );
}
