import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import {
  type Receipt,
  replicaStatusUnavailable,
  type Selection,
} from "../../../../shared/contract";
import {
  type SkillRead,
  sessionSkillsSchema,
  skillSubagentsSchema,
  unmatchedSkillOffers,
  workflowSkillSessionsSchema,
} from "../../../../shared/skills";
import { ActivityReadError, isStaleGeneration, readActivity } from "../../api";
import { LoadError, ReplicaStatusNotice } from "../../receipt";
import { stamp } from "./present";

const labels: Record<SkillRead["state"], string> = {
  loaded: "Loaded",
  failed: "Failed",
  unknown: "Unknown",
};
const tones: Record<SkillRead["state"], string> = {
  loaded: "text-success",
  failed: "text-danger",
  unknown: "text-attention-text",
};
const reasons: Record<NonNullable<SkillRead["reason"]>, string> = {
  "completion-missing": "Call completion was not recorded.",
  "result-missing": "The tool result was not recorded.",
  "exit-status-missing": "The shell exit status was not recorded.",
  "bundle-result-unattributed":
    "The bundle failed and the result does not identify which files were read.",
  "setup-result-unattributed": "The command failed and may have stopped before reading the file.",
  "reader-not-supported": "The command does not establish that the entire skill file was read.",
  "async-completion-unproven":
    "The result shows the command started. Its completion is unverified.",
  "shell-output-unverified": "The transcript has no usable shell output for this read.",
  "partial-read": "The tool returned selected lines. The full guide was not verified.",
  "tool-error": "The read tool reported an error.",
  "nonzero-exit": "The shell reader exited with an error.",
};

export function WorkflowSkillsPanel({
  issue,
  selection,
  receipt,
  reload,
}: {
  issue: string;
  selection: Selection;
  receipt: Receipt;
  reload: () => void;
}) {
  const [selected, setSelected] = useState<{ host: string; sessionId: string }>();
  const path = "/api/timeline/workflow-skill-sessions";
  const params = { issue, generation: receipt.generation };
  const query = useQuery({
    queryKey: [path, selection, params],
    queryFn: ({ signal }) =>
      readActivity(path, workflowSkillSessionsSchema, selection, signal, params),
  });
  if (query.isPending)
    return <p role="status">Looking for sessions recorded by workflow visits…</p>;
  if (query.error) {
    const stale = isStaleGeneration(query.error);
    return (
      <LoadError
        error={query.error}
        action={stale ? "Reload timeline" : "Retry"}
        reload={stale ? reload : () => void query.refetch()}
      />
    );
  }
  if (selected) {
    return (
      <>
        <Button variant="secondary-compact" onClick={() => setSelected(undefined)}>
          Back to workflow sessions
        </Button>
        <SkillsPanel
          group={{ kind: "issue", key: issue }}
          selection={selection}
          receipt={receipt}
          host={selected.host}
          session={selected.sessionId}
          reload={reload}
        />
      </>
    );
  }
  if (query.data.sessions.length === 0)
    return <p>No additional sessions with transcripts were found in this window.</p>;
  return (
    <>
      <p className="ins-note">
        Sessions recorded by workflow visits outside the issue session map.
      </p>
      {query.data.truncated && <p>Narrow the time window to see more sessions.</p>}
      <ul className="space-y-2">
        {query.data.sessions.map((session) => (
          <li key={JSON.stringify([session.host, session.sessionId])}>
            <Button variant="secondary-compact" onClick={() => setSelected(session)}>
              {`${session.role ?? "Unknown role"} · ${session.host} · ${session.sessionId}`}
            </Button>
            {session.cutCoverage && (
              <p className="ins-note">
                {session.cutCoverage.state}. {session.cutCoverage.detail}
              </p>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

type SkillsPanelProps = {
  selection: Selection;
  receipt: Receipt;
  group: { kind: "issue" | "experiment"; key: string };
  host: string;
  session: string;
  reload: () => void;
};

type Subagent = { sessionId: string; role: string | null };

export function SkillsPanel(props: SkillsPanelProps) {
  const [branch, setBranch] = useState<Subagent[]>([]);
  const selected = branch.at(-1);
  const session = selected?.sessionId ?? props.session;
  const parent = selected ? (branch.at(-2)?.sessionId ?? props.session) : undefined;
  return (
    <>
      {parent && (
        <Button variant="secondary-compact" onClick={() => setBranch(branch.slice(0, -1))}>
          Back to parent session
        </Button>
      )}
      <SkillEvidence
        key={session}
        {...props}
        session={session}
        parent={parent}
        role={selected?.role}
        open={(child) => setBranch([...branch, child])}
      />
    </>
  );
}

function SkillEvidence({
  selection,
  receipt,
  group,
  host,
  session,
  reload,
  parent,
  role,
  open,
}: SkillsPanelProps & {
  parent: string | undefined;
  role: string | null | undefined;
  open: (subagent: Subagent) => void;
}) {
  const path = "/api/timeline/skills";
  const params = {
    [group.kind === "issue" ? "issue" : "experimentId"]: group.key,
    host,
    session,
    generation: receipt.generation,
    ...(parent ? { parent } : {}),
  };
  const query = useQuery({
    queryKey: [path, selection, params],
    retry: false,
    async queryFn({ signal }) {
      try {
        return await readActivity(path, sessionSkillsSchema, selection, signal, params);
      } catch (error) {
        if (
          !(error instanceof ActivityReadError) ||
          !["skills_timeout", "skills_unavailable", "busy"].includes(error.code)
        )
          throw error;
        return readActivity(path, sessionSkillsSchema, selection, signal, {
          ...params,
          period: "window",
        });
      }
    },
  });
  if (query.isPending) return <p role="status">Loading skill reads…</p>;
  const replicaHeld =
    query.error instanceof ActivityReadError && query.error.code === "skills_replica_held";
  if (query.error && !(replicaHeld && query.data)) {
    const stale = isStaleGeneration(query.error);
    return (
      <>
        <p className="ins-note">Unknown. The skill reads could not be verified.</p>
        <LoadError
          error={query.error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={stale ? reload : () => void query.refetch()}
        />
      </>
    );
  }
  if (!query.data) return null;
  const [{ reads, earlierReads, offered, callsObserved, appended, workerRole, cutCoverage }] =
    query.data.sessions;
  const historyChecked = earlierReads !== null;
  const replicaCoverage = query.data.receipt.coverage.filter(
    ({ state, detail }) => state === "unknown" && detail === replicaStatusUnavailable
  );
  const priorReads = earlierReads ?? [];
  const unread = unmatchedSkillOffers(
    offered ?? [],
    [...reads, ...priorReads],
    historyChecked && !appended && !replicaHeld && replicaCoverage.length === 0
  );
  const notObserved = unread[0]?.state === "not_observed";
  return (
    <div className="space-y-4">
      <section className="space-y-1">
        <h3 className="font-semibold">
          {parent ? "Subagent" : "Selected session"} · {role ?? workerRole ?? "Role unknown"}
        </h3>
        <p className="ins-note break-all">{session}</p>
        {parent && <p className="ins-note break-all">Parent session {parent}</p>}
        {replicaHeld && query.error && (
          <>
            <p className="ins-note">
              Showing skill evidence read at {new Date(query.dataUpdatedAt).toISOString()}.
            </p>
            <LoadError error={query.error} reload={() => void query.refetch()} />
          </>
        )}
        {replicaCoverage.length > 0 && (
          <p className="ins-note">
            <ReplicaStatusNotice coverage={replicaCoverage} />
          </p>
        )}
        {cutCoverage && (
          <p className="ins-note">
            {cutCoverage.state}. {cutCoverage.detail}
          </p>
        )}
        {!historyChecked && callsObserved !== null && (
          <p className="ins-note">Earlier reads could not be checked.</p>
        )}
        {appended && (
          <p className="ins-note">
            This transcript grew after the selected generation. Confirmed reads are shown. Unmatched
            offers stay unknown until the newer records are included.
          </p>
        )}
        {reads.length === 0 && (
          <p>
            {callsObserved === null ? (
              <>
                <strong className={tones.unknown}>Unknown.</strong> This transcript changed after
                the selected Timeline generation.
              </>
            ) : callsObserved === 0 ? (
              <>
                <strong className={tones.unknown}>Unknown.</strong> No tool-call records were
                available in this window.
              </>
            ) : (
              <>
                <strong className={tones.unknown}>Unknown.</strong> No successful skill read was
                recorded for this session in this window.
              </>
            )}
          </p>
        )}
        {callsObserved !== null && offered === null && (
          <p className="ins-note">
            Unknown which skills were offered. No usable skill list was captured.
          </p>
        )}
        {offered !== null &&
          (offered.length > 0 ? (
            <details>
              <summary>Captured offer inventory ({offered.length})</summary>
              <ul>
                {offered.map((name) => (
                  <li key={name}>{name}</li>
                ))}
              </ul>
            </details>
          ) : (
            <p className="ins-note">The captured inventory listed no skills.</p>
          ))}
        {unread.length > 0 && (
          <details>
            <summary>
              {notObserved
                ? "Not observed · offered with no recorded read through the end of this window"
                : replicaCoverage.length > 0
                  ? "Unknown · replica status unavailable"
                  : !historyChecked
                    ? "Unknown · earlier reads unverified"
                    : appended
                      ? "Unknown · transcript grew after this generation"
                      : "Unknown · offered with no successful read to compare"}{" "}
              ({unread.length})
            </summary>
            <ul>
              {unread.map(({ name }) => (
                <li key={name}>{name}</li>
              ))}
            </ul>
          </details>
        )}
        {priorReads.length > 0 && (
          <details>
            <summary>Reads before this window ({priorReads.length})</summary>
            <SkillReadList reads={priorReads} />
          </details>
        )}
        <SkillReadList reads={reads} />
      </section>
      <SkillSubagents selection={selection} params={params} open={open} />
    </div>
  );
}

function SkillSubagents({
  selection,
  params,
  open,
}: {
  selection: Selection;
  params: Record<string, string>;
  open: (subagent: Subagent) => void;
}) {
  const [offset, setOffset] = useState(0);
  const path = "/api/timeline/skill-subagents";
  const pageParams = { ...params, offset: String(offset) };
  const query = useQuery({
    queryKey: [path, selection, pageParams],
    queryFn: ({ signal }) =>
      readActivity(path, skillSubagentsSchema, selection, signal, pageParams),
    retry: false,
  });
  if (query.isPending)
    return (
      <p className="ins-note" role="status">
        Loading subagents…
      </p>
    );
  if (query.error) return <p className="ins-note">The subagent list could not be checked.</p>;
  const { subagents, total, next } = query.data;
  if (total === 0) return null;
  return (
    <section className="space-y-1">
      <h3 className="font-semibold">Subagents ({total})</h3>
      <ul className="space-y-1">
        {subagents.map((child) => (
          <li key={child.sessionId}>
            <Button variant="secondary-compact" onClick={() => open(child)}>
              {`${child.role ?? "Subagent"} · ${child.sessionId}`}
            </Button>
            {child.cutCoverage && (
              <p className="ins-note">
                {child.cutCoverage.state}. {child.cutCoverage.detail}
              </p>
            )}
          </li>
        ))}
      </ul>
      <div className="flex gap-2">
        {offset > 0 && (
          <Button variant="secondary-compact" onClick={() => setOffset(Math.max(0, offset - 20))}>
            Previous subagents
          </Button>
        )}
        {next !== null && (
          <Button variant="secondary-compact" onClick={() => setOffset(next)}>
            Next subagents
          </Button>
        )}
      </div>
    </section>
  );
}

function SkillReadList({ reads }: { reads: readonly SkillRead[] }) {
  return (
    <ol className="event-list">
      {reads.map((read) => (
        <li key={read.id}>
          <p className="break-all">
            <strong className={tones[read.state]}>{labels[read.state]}</strong> · {read.name}
          </p>
          <p className="ins-note break-all">
            <code>
              {read.file ??
                (read.method === "skill-uri" ? `skill://${read.name}` : "File path unverified")}
            </code>
          </p>
          {read.reason && <p>{reasons[read.reason]}</p>}
          <time className="ins-note" dateTime={read.at}>
            {stamp(read.at)} UTC
          </time>
        </li>
      ))}
    </ol>
  );
}
