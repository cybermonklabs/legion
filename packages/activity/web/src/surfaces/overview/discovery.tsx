import { Button } from "@legion/design/ui";
import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import {
  type Discovery,
  type DiscoveryDecisionInput,
  discoveryDecisionSchema,
  discoverySchema,
} from "../../../../server/surfaces/overview/discovery/contract";
import { errorSchema, type Receipt, selectionParams } from "../../../../shared/contract";
import { Card, Timestamp } from "./layout";
import { PagedRows, readOverviewPage } from "./pages";

type Lead = Discovery["leads"][number];
const checkLabels = {
  "unlinked-session": "Sessions without a known issue link",
  "answered-wait": "Answered requests with an open wait",
  "review-receipts": "Review submissions",
  "estimated-cost": "Estimated cost changes",
  "check-gap": "Time between check attempts",
  "message-flood": "Messages sent to many agents",
} satisfies Record<NonNullable<Discovery["scan"]>["checks"][number]["check"], string>;

async function saveDecision(
  receipt: Receipt,
  observedAt: string,
  decision: DiscoveryDecisionInput
) {
  const params = selectionParams(receipt);
  params.set("generation", receipt.generation);
  params.set("observedAt", observedAt);
  const response = await fetch(`/api/overview/discovery/decision?${params}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(decision),
  });
  const json: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(json);
    throw new Error(
      error.success
        ? error.data.error.message
        : `The decision was not saved (HTTP ${response.status}).`
    );
  }
  const result = discoveryDecisionSchema.safeParse(json);
  if (!result.success) throw new Error("The server returned an invalid decision receipt.");
  return result.data;
}

function DiscoveryRow({
  lead,
  receipt,
  observedAt,
  reload,
}: {
  lead: Lead;
  receipt: Receipt;
  observedAt: string;
  reload: () => Promise<void>;
}) {
  const [dismiss, setDismiss] = useState(false);
  const decided = lead.decision !== null || lead.controllerResponse !== null;
  const mutation = useMutation({
    mutationFn: (decision: DiscoveryDecisionInput) => saveDecision(receipt, observedAt, decision),
    onSuccess: reload,
  });
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const reason = new FormData(event.currentTarget).get("reason");
    if (typeof reason === "string" && reason.trim())
      mutation.mutate({ leadId: lead.id, action: "dismiss", reason: reason.trim() });
  }
  return (
    <li className="overview-item" data-discovery-id={lead.id}>
      <p className="overview-item-title">{lead.text}</p>
      <div className="overview-meta">
        <Timestamp at={lead.occurredAt} />
        {lead.issueKeys.join(", ")}
      </div>
      <div className="overview-actions">
        {lead.evidence.map(({ label, href }) => (
          <a key={href} href={href}>
            {label}
          </a>
        ))}
      </div>
      {lead.cameBack && (
        <p className="overview-hold" data-came-back={lead.cameBack.leadId}>
          <strong>Came back:</strong> an earlier lead about the same thing, from{" "}
          <Timestamp at={lead.cameBack.occurredAt} />, was {lead.cameBack.outcome} by{" "}
          {lead.cameBack.by} at <Timestamp at={lead.cameBack.at} />.
        </p>
      )}
      <details className="overview-section-note overview-muted">
        <summary>What to check</summary>
        <p>{lead.nextCheck}</p>
      </details>
      {mutation.error && (
        <p className="form-error" role="alert">
          {mutation.error.message}
        </p>
      )}
      {!decided && !mutation.isSuccess && !dismiss && (
        <div className="overview-actions">
          <Button
            type="button"
            variant="secondary-compact"
            pending={mutation.isPending}
            onClick={() => mutation.mutate({ leadId: lead.id, action: "confirm" })}
          >
            Confirm
          </Button>
          <Button
            type="button"
            variant="secondary-compact"
            pending={mutation.isPending}
            onClick={() => setDismiss(true)}
          >
            Dismiss
          </Button>
        </div>
      )}
      {lead.decision && (
        <p className="overview-muted">
          {lead.decision.action === "confirm" ? "Confirmed" : "Dismissed"} by {lead.decision.maker}
          {" · "}
          <Timestamp at={lead.decision.decidedAt} />
          {lead.decision.reason && <> · {lead.decision.reason}</>}
        </p>
      )}
      {lead.controllerResponse && (
        <details className="overview-section-note overview-muted">
          <summary>
            {lead.controllerResponse.outcome === "acted" ? "Acted on" : "Dismissed"} by controller
            session {lead.controllerResponse.controllerSession}
            {" · "}
            <Timestamp
              at={lead.controllerResponse.answeredAt ?? lead.controllerResponse.recordedAt}
            />
          </summary>
          <p className="overview-source-text">{lead.controllerResponse.answer}</p>
          <p>
            {/^https?:/.test(lead.controllerResponse.evidenceRef) ? (
              <a className="text-link" href={lead.controllerResponse.evidenceRef}>
                Source message
              </a>
            ) : (
              <>
                Source message: <code>{lead.controllerResponse.evidenceRef}</code>
              </>
            )}
            {lead.controllerResponse.answeredAt === undefined && " · Time saved, not time sent"}
          </p>
        </details>
      )}
      {!decided && !mutation.isSuccess && dismiss && (
        <form onSubmit={submit}>
          <label className="overview-muted">
            Reason for dismissal
            <input name="reason" maxLength={1000} required />
          </label>
          <div className="overview-actions">
            <Button type="submit" variant="primary" pending={mutation.isPending}>
              Save dismissal
            </Button>
            <Button
              type="button"
              variant="secondary-compact"
              pending={mutation.isPending}
              onClick={() => setDismiss(false)}
            >
              Cancel
            </Button>
          </div>
        </form>
      )}
      {mutation.isSuccess && !lead.decision && (
        <p role="status" className="overview-muted">
          Decision saved.
        </p>
      )}
    </li>
  );
}

export function DiscoveryCard({
  discovery,
  receipt,
  observedAt,
  reload,
}: {
  discovery: Discovery;
  receipt: Receipt;
  observedAt: string;
  reload: () => Promise<unknown>;
}) {
  const [showDecided, setShowDecided] = useState(false);
  const [version, setVersion] = useState(0);
  const mayHaveDecisions =
    discovery.next !== null ||
    discovery.leads.some((lead) => lead.decision !== null || lead.controllerResponse !== null);
  async function reloadLeads() {
    await reload();
    setVersion((previous) => previous + 1);
  }
  return (
    <Card
      id="needs-attention"
      title="Needs attention"
      aside={
        mayHaveDecisions && (
          <Button
            type="button"
            variant="secondary-compact"
            aria-pressed={showDecided}
            onClick={() => setShowDecided(!showDecided)}
          >
            {showDecided ? "Hide decisions" : "Show decisions"}
          </Button>
        )
      }
    >
      {discovery.detail && (
        <p className="overview-section-note overview-muted">{discovery.detail}</p>
      )}
      {discovery.scan && (
        <details className="overview-section-note overview-muted">
          <summary>Scan coverage</summary>
          <p>
            <Timestamp at={discovery.scan.from} /> to <Timestamp at={discovery.scan.to} />
          </p>
          <p>
            Scan finished <Timestamp at={discovery.scan.finishedAt} />
          </p>
          <ul>
            {discovery.scan.checks.map((check) => (
              <li key={check.check} className="overview-section-note">
                <strong>{checkLabels[check.check]}</strong>
                <p>
                  {check.error
                    ? `Read failed: ${check.error}`
                    : check.capped
                      ? `Result limited to ${check.limit} leads`
                      : `${check.hits ?? "Unknown"} leads`}
                </p>
                <p>{check.sources.join(", ")}</p>
              </li>
            ))}
            {Object.entries(checkLabels)
              .filter(([name]) => !discovery.scan?.checks.some(({ check }) => check === name))
              .map(([name, label]) => (
                <li key={name} className="overview-section-note">
                  <strong>{label}</strong>
                  <p>Not run in this scan</p>
                </li>
              ))}
          </ul>
        </details>
      )}
      <PagedRows
        queryKey={[
          "overview-discovery",
          receipt.generation,
          receipt.scope,
          receipt.window,
          observedAt,
          discovery.scan?.finishedAt,
          version,
        ]}
        first={{ rows: discovery.leads, next: discovery.next }}
        empty={discovery.scan ? "No leads to show" : "No completed scan for this selection"}
        reload={() => void reloadLeads()}
        filter={(lead) =>
          showDecided || (lead.decision === null && lead.controllerResponse === null)
        }
        render={(lead) => (
          <DiscoveryRow
            key={lead.id}
            lead={lead}
            receipt={receipt}
            observedAt={observedAt}
            reload={reloadLeads}
          />
        )}
        read={async (cursor, signal) => {
          const page = await readOverviewPage(
            "/api/overview/discovery",
            discoverySchema,
            receipt,
            { cursor, generation: receipt.generation, observedAt },
            signal
          );
          return { rows: page.leads, next: page.next };
        }}
      />
    </Card>
  );
}
