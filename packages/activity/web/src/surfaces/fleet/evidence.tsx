import type { Fleet, FleetRow } from "../../../../server/surfaces/fleet/contract";
import type { Window } from "../../../../shared/contract";

// Times show to the minute; the element's title keeps the full time.
const utc = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  year: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

export function Utc({ at }: { at: string }) {
  return (
    <time dateTime={at} title={at}>
      {utc.format(Date.parse(at))} UTC
    </time>
  );
}

// A value this page does not have. The sentence above the roster says what a dash means.
export function Dash({ state }: { state: string }) {
  return (
    <span className="fleet-dash" data-dash={state} title="Not in the store's records, or not read">
      —
    </span>
  );
}

// True when the row has an imported transcript to show records from.
export const hasRecord = ({
  registration,
  transcript,
}: Pick<FleetRow, "registration" | "transcript">) =>
  registration !== "none" && transcript !== "none" && transcript !== "unlinked";

export function WindowBounds({ window }: { window: Window }) {
  return (
    <>
      <Utc at={window.from} /> to <Utc at={window.to} />
    </>
  );
}

export function HostData({ hosts, observedAt }: Pick<Fleet, "hosts" | "observedAt">) {
  const stale = hosts.filter((entry) => entry.stale);
  return (
    <section className="fleet-freshness" aria-labelledby="fleet-freshness-heading">
      <div>
        <h2 id="fleet-freshness-heading">How far each host's data was imported</h2>
        <p className="fleet-muted">
          Roster observed <Utc at={observedAt} />
        </p>
      </div>
      {hosts.length > 0 ? (
        <details className="fleet-hosts">
          <summary>
            {hosts.length} {hosts.length === 1 ? "host" : "hosts"}
            <span className="fleet-muted">{stale.length} may be behind</span>
          </summary>
          <ul aria-label="Imported data by host">
            {hosts.map(({ host, importStarted, newestRecord, sessions }) => (
              <li key={host}>
                <strong>{host}</strong>
                <span>
                  {sessions} {sessions === 1 ? "session" : "sessions"}
                </span>
                <span>
                  {newestRecord === null ? (
                    "No imported record"
                  ) : (
                    <>
                      Newest record <Utc at={newestRecord} />
                    </>
                  )}
                </span>
                <span>
                  {importStarted === null ? (
                    "No committed import"
                  ) : (
                    <>
                      Newest import started <Utc at={importStarted} />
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
      {stale.map(({ host, importStarted, newestRecord }) => (
        <p key={host} className="fleet-behind" role="note" data-host={host}>
          Data from <strong>{host}</strong> may be behind.{" "}
          {newestRecord !== null && (
            <>
              Its newest imported record is from <Utc at={newestRecord} />.{" "}
            </>
          )}
          {importStarted === null ? (
            "It has no committed import."
          ) : (
            <>
              Its newest import started <Utc at={importStarted} />.
            </>
          )}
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
  const { activity, transcript, registration } = row;
  if (registration === "none")
    return (
      <div className="fleet-evidence" data-record="no-session">
        No live session registered
      </div>
    );
  if (transcript === "unlinked")
    return (
      <div className="fleet-evidence" data-record="unlinked">
        The store holds this session, but no copy can be linked to this placement
      </div>
    );
  if (transcript === "none")
    return (
      <div className="fleet-evidence" data-record="no-transcript">
        No imported transcript
      </div>
    );
  if (!activity && transcript === "partial")
    return (
      <div className="fleet-evidence" data-record="unknown">
        <Dash state="unknown" />
      </div>
    );
  if (!activity)
    return (
      <div className="fleet-evidence" data-record="none">
        No record in the imported transcript
      </div>
    );
  return (
    <>
      <div className="fleet-primary" data-record={activity.kind}>
        {recordLabel(activity.kind)}
      </div>
      <div className="fleet-evidence" data-record-at>
        Last imported record <Utc at={activity.at} />
      </div>
    </>
  );
}

export function SessionEvidence({ row }: { row: FleetRow }) {
  const { host, id, title, kind, node, cpu, memory, importHost, issueKeys, registration } = row;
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
      <div className="fleet-evidence" data-placement={kind} data-host={host}>
        {kind === "pod" ? "Pod" : "Box"} · {host} · <abbr title={id}>…{id.slice(-6)}</abbr>
      </div>
      {registration === "unresponsive" && (
        <div className="fleet-evidence" data-stale>
          Session registered, not answering
        </div>
      )}
      {importHost !== null && importHost !== host && (
        <div className="fleet-evidence" data-import-host={importHost}>
          Import host: {importHost}
        </div>
      )}
      {(node || cpu || memory) && (
        <div
          className="fleet-evidence"
          data-node={node ?? undefined}
          data-cpu={cpu ?? undefined}
          data-memory={memory ?? undefined}
        >
          {[node && `Node ${node}`, cpu && `CPU ${cpu}`, memory].filter(Boolean).join(" · ")}
        </div>
      )}
    </>
  );
}

const argumentLabels: Record<string, string | null> = {
  none: null,
  empty: "No arguments",
  object: null,
  text: "Command text not read; repeats compare by hash",
};

export function ToolEvidence({
  row,
  since,
}: {
  row: Pick<FleetRow, "call" | "transcript" | "registration">;
  since: string;
}) {
  const { call, transcript } = row;
  if (!hasRecord(row)) return <Dash state="no-record" />;
  if (call === null && transcript === "partial")
    return (
      <span className="fleet-muted" data-call="unknown">
        <Dash state="unknown" />
      </span>
    );
  if (call === null)
    return (
      <span className="fleet-muted" data-call="none">
        No call recorded
      </span>
    );
  const argumentsLabel =
    call.arguments.kind === "object" && call.arguments.fields === 0
      ? "No arguments"
      : argumentLabels[call.arguments.kind];
  return (
    <>
      <strong className="fleet-primary" data-call={call.tool}>
        {call.tool}
      </strong>
      <div className="fleet-evidence">
        <Utc at={call.at} />
      </div>
      <div className="fleet-evidence" data-repeats={call.repeats ?? "unknown"}>
        {call.repeats === null ? (
          <>
            <Dash state="unknown" /> repeats since <Utc at={since} />
          </>
        ) : (
          <>
            <strong>
              {call.repeats} {call.repeats === 1 ? "repeat" : "repeats"}
            </strong>{" "}
            since <Utc at={since} />
          </>
        )}
      </div>
      {call.firstAt && (
        <div className="fleet-evidence">
          First identical call: <Utc at={call.firstAt} />
        </div>
      )}
      {argumentsLabel && (
        <div className="fleet-evidence" data-arguments={call.arguments.kind}>
          {argumentsLabel}
        </div>
      )}
    </>
  );
}

const starterLabels: Record<string, string> = { agent: "an agent", scheduled: "a schedule" };

export function LaunchEvidence({
  parent,
  starter,
  firstEvent,
  launchRead,
}: Pick<FleetRow, "parent" | "starter" | "firstEvent" | "launchRead">) {
  if (!parent && !starter && !firstEvent)
    return (
      <div className="fleet-muted" data-launch={launchRead ? "none" : "unread"}>
        {launchRead ? "No launch record" : "Launch record not read yet"}
      </div>
    );
  return (
    <>
      {parent && (
        <div className="fleet-evidence" data-parent={parent.id}>
          Recorded parent: <strong title={`${parent.host} · ${parent.id}`}>{parent.title}</strong>
        </div>
      )}
      {starter && (
        <div className="fleet-evidence" data-starter={starter.kind}>
          Started by <strong>{starterLabels[starter.kind]}</strong> ·{" "}
          {starter.at === null ? <Dash state="untimed" /> : <Utc at={starter.at} />}
        </div>
      )}
      {firstEvent && (
        <div className="fleet-evidence" data-first={firstEvent.kind}>
          First recorded event: {recordLabel(firstEvent.kind)} ·{" "}
          {firstEvent.at === null ? <Dash state="untimed" /> : <Utc at={firstEvent.at} />}
        </div>
      )}
      {!launchRead && (
        <div className="fleet-muted" data-launch="unread">
          Launch record not read yet
        </div>
      )}
    </>
  );
}
