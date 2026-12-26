import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { Receipt, Selection } from "../../../../shared/contract";
import {
  type SkillRead,
  sessionSkillsSchema,
  unmatchedSkillOffers,
  workflowSkillSessionsSchema,
} from "../../../../shared/skills";
import { isStaleGeneration, readActivity } from "../../api";
import { LoadError } from "../../receipt";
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
          </li>
        ))}
      </ul>
    </>
  );
}

export function SkillsPanel({
  selection,
  receipt,
  group,
  host,
  session,
  reload,
}: {
  selection: Selection;
  receipt: Receipt;
  group: { kind: "issue" | "experiment"; key: string };
  host: string;
  session: string;
  reload: () => void;
}) {
  const path = "/api/timeline/skills";
  const params = {
    [group.kind === "issue" ? "issue" : "experimentId"]: group.key,
    host,
    session,
    generation: receipt.generation,
  };
  const query = useQuery({
    queryKey: [path, selection, params],
    queryFn: ({ signal }) => readActivity(path, sessionSkillsSchema, selection, signal, params),
  });
  const priorParams = { ...params, period: "before" };
  const priorQuery = useQuery({
    queryKey: [path, selection, priorParams],
    queryFn: ({ signal }) =>
      readActivity(path, sessionSkillsSchema, selection, signal, priorParams),
    enabled: query.isSuccess,
    retry: false,
  });
  if (query.isPending) return <p role="status">Loading skill reads…</p>;
  if (query.error) {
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
  const { treeObserved, sessions } = query.data;
  const priorBySession = new Map(priorQuery.data?.sessions.map((row) => [row.sessionId, row]));
  return (
    <div className="space-y-4">
      <p className="ins-note">Evidence for this session tree and the selected time window.</p>
      {!treeObserved && (
        <p className="ins-note">Subagent links are unavailable for this session.</p>
      )}
      {sessions.map(
        ({
          sessionId,
          parentSession,
          role,
          workerRole,
          depth,
          callsObserved,
          reads,
          offered,
          appended,
        }) => {
          const prior = priorBySession.get(sessionId);
          const priorReads = prior?.reads ?? [];
          const historyChecked = prior !== undefined && prior.callsObserved !== null;
          const transcriptGrew = appended || prior?.appended;
          const unread = unmatchedSkillOffers(
            offered ?? [],
            [...reads, ...priorReads],
            historyChecked && !transcriptGrew
          );
          const notObserved = unread[0]?.state === "not_observed";
          const selected = sessionId === session;
          const subagent = !selected || (depth === null ? parentSession !== null : depth > 0);
          const sessionLabel = subagent
            ? "Subagent"
            : depth === 0
              ? "Worker session"
              : "Selected session";
          return (
            <section key={sessionId} className="space-y-1">
              <h3 className="font-semibold">
                {sessionLabel}
                {selected && subagent ? " (selected)" : ""} ·{" "}
                {(!subagent ? (workerRole ?? role) : (role ?? workerRole)) ?? "Role unknown"}
              </h3>
              <p className="ins-note break-all">{sessionId}</p>
              {subagent && workerRole && role && workerRole !== role && (
                <p className="ins-note">Worker role {workerRole}</p>
              )}
              {subagent && parentSession && (
                <p className="ins-note break-all">Parent session {parentSession}</p>
              )}
              {!historyChecked && callsObserved !== null && (
                <p className="ins-note">
                  {priorQuery.isPending
                    ? "Checking reads before this window…"
                    : "Earlier reads could not be checked."}
                </p>
              )}
              {transcriptGrew && (
                <p className="ins-note">
                  This transcript grew after the selected generation. Confirmed reads are shown.
                  Unmatched offers stay unknown until the newer records are included.
                </p>
              )}
              {reads.length === 0 && (
                <p>
                  {callsObserved === null ? (
                    <>
                      <strong className={tones.unknown}>Unknown.</strong> This transcript changed
                      after the selected Timeline generation.
                    </>
                  ) : callsObserved === 0 ? (
                    <>
                      <strong className={tones.unknown}>Unknown.</strong> No tool-call records were
                      available in this window.
                    </>
                  ) : (
                    <>
                      <strong className={tones.unknown}>Unknown.</strong> No successful skill read
                      was recorded for this session in this window.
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
                      : !historyChecked
                        ? "Unknown · earlier reads unverified"
                        : transcriptGrew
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
          );
        }
      )}
    </div>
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
