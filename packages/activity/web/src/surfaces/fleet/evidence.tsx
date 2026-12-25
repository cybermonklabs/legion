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

export function HostData({ hosts, observedAt }: Pick<Fleet, "hosts" | "observedAt">) {
  const behind = hosts.filter((entry) => entry.behind);
  return (
    <section className="fleet-freshness" aria-labelledby="fleet-freshness-heading">
      <div>
        <h2 id="fleet-freshness-heading">How far each host's data was read</h2>
        <p className="fleet-muted">
          Roster observed <Utc at={observedAt} />
        </p>
      </div>
      {hosts.length > 0 ? (
        <details className="fleet-hosts">
          <summary>
            {hosts.length} {hosts.length === 1 ? "host" : "hosts"}
            <span className="fleet-muted">{behind.length} behind</span>
          </summary>
          <ul aria-label="Data read by host">
            {hosts.map(({ host, readThrough, newestRecord, sessions }) => (
              <li key={host}>
                <strong>{host}</strong>
                <span>
                  {sessions} {sessions === 1 ? "session" : "sessions"}
                </span>
                <span>
                  Read through <Utc at={readThrough} />
                </span>
                <span>
                  {newestRecord === null ? (
                    "No record"
                  ) : (
                    <>
                      Newest record <Utc at={newestRecord} />
                    </>
                  )}
                </span>
              </li>
            ))}
          </ul>
        </details>
      ) : (
        <p className="fleet-muted">No session in this scope has an imported transcript.</p>
      )}
      {behind.map(({ host, readThrough, newestRecord }) => (
        <p key={host} className="fleet-behind" role="note">
          Data from <strong>{host}</strong> is behind.{" "}
          {newestRecord !== null && (
            <>
              Its newest record is from <Utc at={newestRecord} />.{" "}
            </>
          )}
          Its data was read through <Utc at={readThrough} />.
        </p>
      ))}
    </section>
  );
}

const recordLabels: Record<string, string> = {
  user: "User input",
  assistant: "Assistant output",
  thinking: "Assistant reasoning",
  tool_call: "Tool call",
  tool_result: "Tool result",
  error: "Error",
  compaction: "Compaction",
};
const recordLabel = (kind: string) => recordLabels[kind] ?? kind.replaceAll("_", " ");

export function ActivityEvidence({ row }: { row: FleetRow }) {
  const { activity, readThrough, importHost } = row;
  if (!activity)
    return (
      <div className="fleet-evidence">
        {importHost === null ? "No imported transcript" : "No record in the imported transcript"}
      </div>
    );
  return (
    <>
      <div className="fleet-primary">{recordLabel(activity.kind)}</div>
      <div className="fleet-evidence">
        No record since <Utc at={activity.at} />
        {readThrough === null ? (
          ", data read time unknown"
        ) : (
          <>
            , data read through <Utc at={readThrough} />
          </>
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
          First recorded event: {recordLabel(firstEvent.kind)} · <Utc at={firstEvent.at} />
        </div>
      )}
    </>
  );
}
