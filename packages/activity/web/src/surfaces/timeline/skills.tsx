import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import {
  type Receipt,
  replicaStatusCoverageFor,
  type Selection,
} from "../../../../shared/contract";
import { apiRoutes, loadingAttribute } from "../../../../shared/page-markers";
import {
  readableSessionSkillsSchema,
  type SkillRead,
  skillCallTimeUnknownSource,
  skillOfferInventoryUnknownSource,
  skillSubagentsLoadingSource,
  skillSubagentsReplacedSource,
  skillSubagentsSchema,
  skillTranscriptCoverage,
  skillTranscriptCoverageUnknownDetail,
  unmatchedSkillOffers,
  workflowSkillSessionsLoadingSource,
  workflowSkillSessionsReplacedSource,
  workflowSkillSessionsSchema,
} from "../../../../shared/skills";
import { ActivityReadError, isStaleGeneration, readActivity } from "../../api";
import { readTag } from "../../query-client";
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
  "result-missing": "No usable result was recorded for this read.",
  "exit-status-missing": "The shell exit status was not recorded.",
  "bundle-result-unattributed": "The result does not establish which files the tool read in full.",
  "setup-result-unattributed": "The command failed and may have stopped before reading the file.",
  "reader-not-supported": "The recorded request and result do not establish a whole guide read.",
  "async-completion-unproven":
    "The result shows the command started. Its completion is unverified.",
  "shell-output-unverified": "The transcript has no usable shell output for this read.",
  "partial-read": "The transcript contains only part of this read.",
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
  const path = apiRoutes.timelineWorkflowSkillSessions;
  const params = { issue, generation: receipt.generation };
  const query = useQuery({
    queryKey: [path, selection, params],
    meta: { readRole: "press" },
    queryFn: (context) =>
      readActivity(
        path,
        workflowSkillSessionsSchema,
        selection,
        context.signal,
        params,
        readTag(context, selection)
      ),
  });
  if (query.isPending)
    return (
      <p role="status" {...{ [loadingAttribute]: "" }}>
        Looking for sessions recorded by workflow visits…
      </p>
    );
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
  const { receipt: workflowReceipt, sessions, truncated } = query.data;
  const workflowNotices = workflowReceipt.coverage
    .filter(
      ({ source, detail }) =>
        detail &&
        (source === workflowSkillSessionsReplacedSource ||
          source === workflowSkillSessionsLoadingSource)
    )
    .map(({ source, host, detail }) => (
      <p key={`${source}:${host}`} className="ins-note" role="status">
        {detail}
      </p>
    ));
  const replicaCoverage = replicaStatusCoverageFor(workflowReceipt.coverage, "skillReads");
  const replicaNotice = replicaCoverage.length > 0 && (
    <p className="ins-note">
      <ReplicaStatusNotice coverage={replicaCoverage} />
    </p>
  );
  if (sessions.length === 0)
    return (
      <>
        {replicaNotice}
        {workflowNotices.length > 0 ? (
          workflowNotices
        ) : (
          <p>No additional sessions with transcripts were found in this window.</p>
        )}
      </>
    );
  return (
    <>
      <p className="ins-note">
        Sessions recorded by workflow visits outside the issue session map.
      </p>
      {workflowNotices}
      {replicaNotice}
      {truncated && <p>Narrow the time window to see more sessions.</p>}
      <ul className="space-y-2">
        {sessions.map((session) => (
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
  const params = {
    [props.group.kind === "issue" ? "issue" : "experimentId"]: props.group.key,
    host: props.host,
    session,
    generation: props.receipt.generation,
    ...(parent ? { parent } : {}),
  };
  return (
    <>
      {parent && (
        <Button variant="secondary-compact" onClick={() => setBranch(branch.slice(0, -1))}>
          Back to parent session
        </Button>
      )}
      <div key={session} className="space-y-4">
        <SkillEvidence
          selection={props.selection}
          host={props.host}
          session={session}
          reload={props.reload}
          params={params}
          parent={parent}
          role={selected?.role}
        />
        <SkillSubagents
          selection={props.selection}
          params={params}
          open={(child) => setBranch([...branch, child])}
        />
      </div>
    </>
  );
}

function SkillEvidence({
  selection,
  host,
  session,
  reload,
  params,
  parent,
  role,
}: Pick<SkillsPanelProps, "selection" | "host" | "session" | "reload"> & {
  params: Record<string, string>;
  parent: string | undefined;
  role: string | null | undefined;
}) {
  const path = apiRoutes.timelineSkills;
  const query = useQuery({
    queryKey: [path, selection, params],
    retry: false,
    meta: { readRole: "press" },
    async queryFn(context) {
      const tag = readTag(context, selection);
      try {
        return await readActivity(
          path,
          readableSessionSkillsSchema,
          selection,
          context.signal,
          params,
          tag
        );
      } catch (error) {
        if (
          !(error instanceof ActivityReadError) ||
          !["skills_timeout", "skills_unavailable", "busy"].includes(error.code)
        )
          throw error;
        return readActivity(
          path,
          readableSessionSkillsSchema,
          selection,
          context.signal,
          {
            ...params,
            period: "window",
          },
          tag
        );
      }
    },
  });
  if (query.isPending)
    return (
      <p role="status" {...{ [loadingAttribute]: "" }}>
        Loading skill reads…
      </p>
    );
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
  const { coverage } = query.data.receipt;
  const transcriptCoverage =
    callsObserved === null ? skillTranscriptCoverage(coverage, host) : undefined;
  const hostCoverage = coverage.find((row) => row.source === "transcripts" && row.host === host);
  const hostState = hostCoverage?.state ?? "unknown";
  const hostIssue =
    hostState === "complete"
      ? null
      : hostCoverage?.detail ||
        (hostState === "partial" && hostCoverage?.through
          ? `Transcripts are complete through ${stamp(hostCoverage.through)} UTC.`
          : skillTranscriptCoverageUnknownDetail);
  const inventoryIssue = coverage.find(
    (row) => row.source === skillOfferInventoryUnknownSource && row.host === host
  )?.detail;
  const transcriptIssue =
    callsObserved === null
      ? (transcriptCoverage?.detail ??
        "The transcript evidence could not be verified for this generation.")
      : null;
  const historyChecked = earlierReads !== null;
  const replicaCoverage = replicaStatusCoverageFor(query.data.receipt.coverage, "skillOffers");
  const priorReads = earlierReads ?? [];
  const unread = unmatchedSkillOffers(
    offered ?? [],
    [...reads, ...priorReads],
    historyChecked &&
      callsObserved !== null &&
      !appended &&
      hostState === "complete" &&
      !replicaHeld &&
      replicaCoverage.length === 0
  );
  const notObserved = unread[0]?.state === "not_observed";
  const unknownOfferReason =
    transcriptCoverage?.source === skillCallTimeUnknownSource
      ? transcriptCoverage.detail
      : transcriptIssue
        ? "transcript evidence is incomplete"
        : hostIssue
          ? "selected host transcript coverage is incomplete"
          : replicaCoverage.length > 0
            ? "replica status unavailable"
            : !historyChecked
              ? "earlier reads unverified"
              : appended
                ? "transcript grew after this generation"
                : "offered with no successful read to compare";
  return (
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
      {appended && !transcriptIssue && (
        <p className="ins-note">
          This transcript grew after the selected generation. Confirmed reads are shown. Unmatched
          offers stay unknown until the newer records are included.
        </p>
      )}
      {transcriptIssue || hostIssue ? (
        <p
          role="status"
          aria-label="Skill read coverage"
          data-state={transcriptIssue ? "unknown" : hostState}
        >
          <strong className={tones.unknown}>
            {transcriptIssue || hostState === "unknown" ? "Unknown." : "Partial coverage."}
          </strong>{" "}
          {hostIssue && transcriptIssue?.includes(hostIssue)
            ? transcriptIssue
            : [transcriptIssue, hostIssue].filter(Boolean).join(" ")}
        </p>
      ) : reads.length === 0 && callsObserved === 0 ? (
        <p role="status" aria-label="Skill read coverage" data-state="empty">
          No tool calls were recorded in this window.
        </p>
      ) : reads.length === 0 ? (
        <p role="status" aria-label="Skill read coverage" data-state="unknown">
          <strong className={tones.unknown}>Unknown.</strong> No successful skill read was recorded
          for this session in this window.
        </p>
      ) : null}
      {offered === null && (inventoryIssue || callsObserved !== null) && (
        <p className="ins-note">
          {inventoryIssue ??
            "The offer inventory could not be verified through the end of this window."}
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
              : `Unknown · ${unknownOfferReason}`}{" "}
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
  const path = apiRoutes.timelineSkillSubagents;
  const pageParams = { ...params, offset: String(offset) };
  const query = useQuery({
    queryKey: [path, selection, pageParams],
    meta: { readRole: "press" },
    queryFn: (context) =>
      readActivity(
        path,
        skillSubagentsSchema,
        selection,
        context.signal,
        pageParams,
        readTag(context, selection)
      ),
    retry: false,
  });
  if (query.isPending)
    return (
      <p className="ins-note" role="status" {...{ [loadingAttribute]: "" }}>
        Loading subagents…
      </p>
    );
  if (query.error)
    return (
      <p className="ins-note">
        {query.error instanceof ActivityReadError
          ? `Subagents unknown. ${query.error.message}`
          : "The subagent list could not be checked."}
      </p>
    );
  const { receipt, subagents, total, next } = query.data;
  const parentCoverage = params.host
    ? skillTranscriptCoverage(receipt.coverage, params.host)
    : undefined;
  const childCoverage = receipt.coverage.filter(
    (row) =>
      (row.source === skillSubagentsLoadingSource || row.source === skillSubagentsReplacedSource) &&
      row.host === params.host &&
      row.state === "partial" &&
      row.detail
  );
  const replicaCoverage = replicaStatusCoverageFor(receipt.coverage, "skillReads");
  if (total === 0)
    return replicaCoverage.length > 0 ? (
      <p className="ins-note">
        <ReplicaStatusNotice coverage={replicaCoverage} />
      </p>
    ) : null;
  return (
    <section className="space-y-1">
      <h3 className="font-semibold">Subagents ({total})</h3>
      {replicaCoverage.length > 0 && (
        <p className="ins-note">
          <ReplicaStatusNotice coverage={replicaCoverage} />
        </p>
      )}
      {parentCoverage && <p className="ins-note">{parentCoverage.detail}</p>}
      {childCoverage.map(({ source, detail }) => (
        <p key={source} className="ins-note">
          {detail}
        </p>
      ))}
      <ul className="space-y-1">
        {subagents.map((child) => (
          <li key={child.sessionId}>
            <Button variant="secondary-compact" onClick={() => open(child)}>
              {`${child.role ?? "Subagent"} · ${child.sessionId}`}
            </Button>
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
