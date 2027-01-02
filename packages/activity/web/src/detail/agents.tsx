import { Button } from "@legion/design/ui";
import type { Receipt, Selection } from "../../../shared/contract";
import { rolesSchema, sessionsSchema } from "../../../shared/timeline";
import { useActivityPages } from "../pages";
import { LoadError } from "../receipt";
import { groupParam, sessionName, type Target } from "../surfaces/timeline/inspector";
import { Lane, Ruler } from "../surfaces/timeline/plot";
import { words } from "../surfaces/timeline/present";
import { type DetailTarget, detailParameter, detailValue } from "./address";
import { openDetail } from "./open";
import { ago } from "./words";

/** One agent of the chart: a role of an issue, or one session. */
interface Agent {
  key: string;
  name: string;
  what: string;
  buckets: number[] | null;
  open: DetailTarget | null;
}

/** The address of a detail on this page, for a link that also opens in a new tab. */
function detailHref(target: DetailTarget) {
  const params = new URLSearchParams(location.search);
  params.set(detailParameter, detailValue(target));
  return `${location.pathname}?${params}`;
}

/** "Active now" or "Idle 3 h", from the last bucket with recorded activity. */
function lastActive(buckets: number[] | null, bucketMs: number, windowTo: string, from: string) {
  if (buckets === null) return "Activity not known";
  const last = buckets.findLastIndex((count) => count > 0);
  if (last === -1) return "No activity in this window";
  const end = Math.min(Date.parse(windowTo), Date.parse(from) + (last + 1) * bucketMs);
  const idle = Date.parse(windowTo) - end;
  return idle < bucketMs ? "Active now" : `Idle ${ago(idle)}`;
}

function detailGroup(target: Target) {
  return target.group.kind === "issue"
    ? ({ kind: "issue", key: target.group.key } as const)
    : ({ kind: "experiment", id: target.group.key } as const);
}

/**
 * The agents of an issue, a role or a session over the window: one row each, with its role, what
 * it does now, and its bar. This part is kept apart so a new chart can take its place.
 */
export function Agents({
  target,
  selection,
  receipt,
  bucketMs,
}: {
  target: Target;
  selection: Selection;
  receipt: Receipt;
  bucketMs: number;
}) {
  const group = detailGroup(target);
  const params = { [groupParam(target.group)]: target.group.key, generation: receipt.generation };
  const roles = useActivityPages(
    "/api/timeline/roles",
    rolesSchema,
    selection,
    params,
    (page) => page.roles,
    target.kind === "group"
  );
  const sessions = useActivityPages(
    "/api/timeline/sessions",
    sessionsSchema,
    selection,
    target.kind === "role" ? { ...params, role: target.role.role } : {},
    (page) => page.sessions,
    target.kind === "role"
  );
  const { from, to } = receipt.window;
  const agents: Agent[] =
    target.kind === "group"
      ? (roles.data?.pages.flatMap((page) => page.roles.rows) ?? []).map((row) => ({
          key: row.role,
          name: words(row.role),
          what: `${lastActive(row.buckets, bucketMs, to, from)} · ${row.sessions === 1 ? "1 session" : `${row.sessions} sessions`}`,
          buckets: row.buckets,
          open: { kind: "role", group, role: row.role },
        }))
      : target.kind === "role"
        ? (sessions.data?.pages.flatMap((page) => page.sessions.rows) ?? []).map((row) => ({
            key: `${row.host}/${row.sessionId}`,
            name: sessionName(row),
            what: lastActive(row.buckets, bucketMs, to, from),
            buckets: row.buckets,
            open: {
              kind: "session",
              group,
              role: target.role.role,
              host: row.host,
              session: row.sessionId,
            },
          }))
        : [
            {
              key: "session",
              name: words(target.role.role),
              what: lastActive(target.session.buckets, bucketMs, to, from),
              buckets: target.session.buckets,
              open: null,
            },
          ];
  const query = target.kind === "group" ? roles : target.kind === "role" ? sessions : null;
  const ceiling = Math.max(1, ...agents.flatMap(({ buckets }) => buckets ?? []));
  const duration = Date.parse(to) - Date.parse(from);
  return (
    <section className="detail-section" aria-labelledby="detail-agents">
      <h3 id="detail-agents">{target.kind === "session" ? "This session" : "Agents"}</h3>
      {query?.isPending && <p role="status">Loading agents…</p>}
      {query?.error && <LoadError error={query.error} action="Retry" reload={query.refetch} />}
      {query && !query.isPending && !query.error && agents.length === 0 && (
        <p className="detail-muted">No agent recorded in this window.</p>
      )}
      {agents.length > 0 && (
        <div className="detail-agents">
          <div className="detail-agent detail-agent-ruler" aria-hidden="true">
            <span />
            <Ruler window={receipt.window} now={"hours" in selection.window} />
          </div>
          <ul>
            {agents.map((agent) => (
              <li className="detail-agent" key={agent.key}>
                <div className="detail-agent-name">
                  {agent.open ? (
                    <a
                      className="text-link"
                      href={detailHref(agent.open)}
                      onClick={(event) => {
                        if (event.metaKey || event.ctrlKey || event.shiftKey) return;
                        event.preventDefault();
                        if (agent.open) openDetail(agent.open, { opener: event.currentTarget });
                      }}
                    >
                      {agent.name}
                    </a>
                  ) : (
                    <strong>{agent.name}</strong>
                  )}
                  <span className="detail-muted">{agent.what}</span>
                </div>
                <Lane
                  buckets={agent.buckets}
                  ceiling={ceiling}
                  inspect={() => undefined}
                  label={agent.name}
                  bucketMs={bucketMs}
                  duration={duration}
                />
              </li>
            ))}
          </ul>
        </div>
      )}
      {query?.hasNextPage && (
        <Button
          variant="secondary-compact"
          pending={query.isFetchingNextPage}
          onClick={() => void query.fetchNextPage()}
        >
          More agents
        </Button>
      )}
    </section>
  );
}
