import type { AgentStreamToolApproval } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";
import { apiErrorMessage, toolApprovalRequest } from "../../../api/client";
import { borderDefault, inputClasses } from "../../../theme/shell-classes";
import { useKeyedWrite } from "../../writes/useKeyedWrite";

function PendingRequest({
  approval,
  sessionId,
}: {
  approval: AgentStreamToolApproval;
  sessionId: string;
}): ReactNode {
  const [reason, setReason] = useState("");
  const [notice, setNotice] = useState<string>();
  const [submitted, setSubmitted] = useState(false);
  const submitting = useRef(false);
  const write = useKeyedWrite({
    inline: true,
    label: (decision: "approve" | "deny") =>
      `${decision === "approve" ? "Approve" : "Deny"} ${approval.toolName}`,
    made: "submitted",
    target: () => `tool-approval:${sessionId}:${approval.turnId}:${approval.id}`,
    request: (decision: "approve" | "deny") =>
      toolApprovalRequest(sessionId, {
        request_id: approval.id,
        turn_id: approval.turnId,
        decision,
        ...(decision === "deny" && approval.acceptsReason && reason !== "" ? { reason } : {}),
      }),
  });
  const submit = async (decision: "approve" | "deny") => {
    if (submitting.current) return;
    submitting.current = true;
    try {
      const result = await write.mutateAsync(decision);
      if (result?.outcome === "submitted") {
        setSubmitted(true);
        return;
      }
      setNotice(
        result?.outcome === "refused"
          ? "The session refused this decision."
          : "The request is unavailable."
      );
    } catch (error) {
      setNotice(apiErrorMessage(error, "Dispatch could not confirm receipt. Check the tool call."));
    }
    submitting.current = false;
  };
  if (submitted) return <p role="status">Decision submitted. Waiting for the tool.</p>;
  return (
    <>
      {approval.acceptsReason && (
        <label className="block text-sm">
          Reason for denial (optional)
          <textarea
            className={`block w-full rounded-lg px-3 py-2 ${inputClasses(false)}`}
            onChange={(event) => setReason(event.target.value)}
            value={reason}
          />
        </label>
      )}
      <div className="flex flex-wrap gap-2">
        <Button onClick={() => void submit("approve")} pending={write.isPending} variant="primary">
          Approve
        </Button>
        <Button onClick={() => void submit("deny")} pending={write.isPending} variant="secondary">
          Deny
        </Button>
      </div>
      {notice && <p role="status">{notice}</p>}
    </>
  );
}

export function ToolApproval({
  approval,
  sessionId,
}: {
  approval: AgentStreamToolApproval;
  sessionId: string | undefined;
}): ReactNode {
  const { state, decider } = approval;
  const attribution = decider?.kind === "person" ? `by ${decider.name}` :
    decider?.kind === "terminal" ? "in the terminal" : "(who decided: not recorded)";
  return (
    <section
      aria-label={`Tool request: ${approval.toolName}`}
      className={`my-2 min-w-0 space-y-2 rounded-lg border p-3 text-sm ${borderDefault}`}
      data-approval-id={approval.id}
      data-tool-call-id={approval.toolCallId}
      data-turn-id={approval.turnId}
    >
      <strong className="[overflow-wrap:anywhere]" data-testid="agent-approval-tool">
        {approval.toolName}
      </strong>
      <pre className="max-h-64 overflow-auto whitespace-pre-wrap [overflow-wrap:anywhere]" data-testid="agent-approval-input">
        {JSON.stringify(approval.input, null, 2)}
      </pre>
      {state === "pending" && sessionId !== undefined ? (
        <PendingRequest approval={approval} sessionId={sessionId} />
      ) : (
        <p data-testid="agent-approval-outcome" role="status">
          {state === "approved" || state === "denied"
            ? `${state === "approved" ? "Approved" : "Denied"} ${attribution}`
            : state === "cancelled" ? "Cancelled" : state === "unknown" ? "Outcome unknown" : "Waiting for a decision"}
          {approval.reason && <span className="block whitespace-pre-wrap [overflow-wrap:anywhere]">{approval.reason}</span>}
        </p>
      )}
    </section>
  );
}
