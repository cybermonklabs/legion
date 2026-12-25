import type { Fleet, FleetRow } from "../../../../server/surfaces/fleet/contract";
import type { Window } from "../../../../shared/contract";

const utc = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  timeZone: "UTC",
});

export function Utc({ at }: { at: string }) {
  return (
    <time dateTime={at} title={at}>
      {utc.format(Date.parse(at))} UTC
    </time>
  );
}

export function WindowBounds({ window }: { window: Window }) {
  return (
    <>
      <Utc at={window.from} /> to <Utc at={window.to} />
    </>
  );
}

export function HostFreshness({ hosts, observedAt }: Pick<Fleet, "hosts" | "observedAt">) {
  const totals = { complete: 0, partial: 0, unknown: 0 };
  for (const { state } of hosts) totals[state]++;
  return (
    <section className="fleet-freshness" aria-labelledby="fleet-freshness-heading">
      <div>
        <h2 id="fleet-freshness-heading">Host import freshness</h2>
        <p className="fleet-muted">
          Roster observed <Utc at={observedAt} />
        </p>
      </div>
      {hosts.length > 0 ? (
        <details className="fleet-hosts">
          <summary>
            {hosts.length} {hosts.length === 1 ? "host" : "hosts"}
            <span className="fleet-muted">
              {totals.complete} complete · {totals.partial} partial · {totals.unknown} unknown
            </span>
          </summary>
          <ul aria-label="Imports by placement host">
            {hosts.map(({ host, state, through, sessions }) => (
              <li key={host}>
                <strong>{host}</strong>
                <span>
                  {sessions} {sessions === 1 ? "session" : "sessions"}
                </span>
                <span className="fleet-status" data-state={state}>
                  {state}
                </span>
                <span>
                  {through === null ? (
                    "Import time unknown"
                  ) : (
                    <>
                      Through <Utc at={through} />
                    </>
                  )}
                </span>
              </li>
            ))}
          </ul>
        </details>
      ) : (
        <p className="fleet-muted">No placement hosts reported in this scope.</p>
      )}
    </section>
  );
}

const activityLabels = { quiet: "Quiet", recent: "Recent", unknown: "Unknown" } as const;

export function ActivityEvidence({
  row,
  cut,
  hostImport,
}: {
  row: FleetRow;
  cut: number;
  hostImport: Fleet["hosts"][number] | undefined;
}) {
  const { activity, fileThrough, state, importHost } = row;
  const stale = fileThrough !== null && Date.parse(fileThrough) < cut;
  return (
    <>
      <span className="fleet-status" data-state={state}>
        {activityLabels[state]}
      </span>
      <div className="fleet-evidence">
        {activity ? (
          <>
            {activity.kind.replaceAll("_", " ")} · <Utc at={activity.at} />
          </>
        ) : importHost === null ? (
          "No imported transcript"
        ) : (
          "No activity recorded"
        )}
      </div>
      <div className="fleet-evidence" data-stale={stale || undefined}>
        {fileThrough === null ? (
          "No file receipt"
        ) : (
          <>
            {stale ? "Stale · checked through" : "Checked through"} <Utc at={fileThrough} />
          </>
        )}
      </div>
      <div className="fleet-evidence">
        {hostImport?.through ? (
          <>
            Host import {hostImport.state === "partial" ? "partial through" : "through"}{" "}
            <Utc at={hostImport.through} />
          </>
        ) : (
          "Host import time unknown"
        )}
      </div>
    </>
  );
}

export function SessionEvidence({ row }: { row: FleetRow }) {
  const { host, id, title, kind, node, cpu, memory, importHost, issueKeys } = row;
  return (
    <>
      <strong className="fleet-primary">{title}</strong>
      {issueKeys.length > 0 && (
        <ul className="fleet-issues" aria-label="Recorded issue links">
          {issueKeys.map((issue) => (
            <li key={issue}>{issue}</li>
          ))}
        </ul>
      )}
      <div className="fleet-evidence">
        {kind === "pod" ? "Pod" : "Box"} · {host} · <abbr title={id}>…{id.slice(-6)}</abbr>
      </div>
      {importHost !== null && importHost !== host && (
        <div className="fleet-evidence">Import host: {importHost}</div>
      )}
      {(node || cpu || memory) && (
        <div className="fleet-evidence">
          {[node && `Node ${node}`, cpu && `CPU ${cpu}`, memory].filter(Boolean).join(" · ")}
        </div>
      )}
    </>
  );
}

export function ToolEvidence({ call }: Pick<FleetRow, "call">) {
  if (call === null) return <span className="fleet-muted">No call recorded</span>;
  return (
    <>
      <strong className="fleet-primary">{call.tool}</strong>
      <div className="fleet-evidence">
        <Utc at={call.at} />
      </div>
      <div className="fleet-evidence">
        {call.repeats === null ? (
          "Repeat count unknown"
        ) : (
          <>
            <strong>
              {call.repeats} {call.repeats === 1 ? "repeat" : "repeats"}
            </strong>{" "}
            in window
          </>
        )}
      </div>
      {call.firstAt && (
        <div className="fleet-evidence">
          First match in window: <Utc at={call.firstAt} />
        </div>
      )}
      {call.arguments && <div className="fleet-evidence">{call.arguments}</div>}
    </>
  );
}

const eventLabels: Record<string, string> = {
  user: "User input",
  assistant: "Assistant output",
  thinking: "Assistant reasoning",
  tool_call: "Tool call",
};

export function LaunchEvidence({
  parent,
  starter,
  firstEvent,
}: Pick<FleetRow, "parent" | "starter"> & {
  firstEvent?: FleetRow["firstEvent"];
}) {
  return (
    <>
      <div className="fleet-evidence">
        Recorded parent:{" "}
        {parent ? (
          <strong title={`${parent.host} · ${parent.id}`}>{parent.title}</strong>
        ) : (
          "None recorded"
        )}
      </div>
      <div className="fleet-evidence">
        Started by:{" "}
        {starter ? (
          <>
            <strong>{starter.by}</strong> · <Utc at={starter.at} />
          </>
        ) : (
          "Unknown"
        )}
      </div>
      {firstEvent && (
        <div className="fleet-evidence">
          First recorded event:{" "}
          {eventLabels[firstEvent.kind] ?? firstEvent.kind.replaceAll("_", " ")} ·{" "}
          <Utc at={firstEvent.at} />
        </div>
      )}
    </>
  );
}
