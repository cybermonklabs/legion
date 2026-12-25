import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { CredentialSession } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import {
  type CredentialSessionLine,
  type CredentialSessionRow,
  type CredentialSessionSource,
  credentialSessionLines,
} from "./logic/session";

const SOURCE_PREFIX: Record<CredentialSessionSource, string> = {
  enrollment: "The session that enrolled: ",
  recorded: "The agent session its pod's Sandbox records: ",
  request: "",
};

function statusText(line: CredentialSessionLine, refilling: boolean): string {
  switch (line.status.kind) {
    case "running":
      return ` · ${line.id} · ${line.status.place.dir} · ${line.status.place.machineId}`;
    case "not-running":
      return ` · ${line.id} isn't running.`;
    case "unknown":
      return refilling
        ? ` · couldn't check whether ${line.id} is running. ${AGENT_LIST_REFILLING}`
        : ` · couldn't check whether ${line.id} is running.`;
  }
}

function CredentialSessionLineText({
  line,
  refilling,
}: {
  line: CredentialSessionLine;
  refilling: boolean;
}): ReactNode {
  return (
    <span className={`${textMutedOnCanvas} [overflow-wrap:anywhere]`}>
      {line.source === null ? "" : SOURCE_PREFIX[line.source]}
      <AgentName sessionId={line.id} storedTitle={undefined} />
      {statusText(line, refilling)}
    </span>
  );
}

export function CredentialSessionLines({
  agents,
  isError,
  isPending,
  refilling,
  session,
}: {
  agents: readonly CredentialSessionRow[];
  isError: boolean;
  isPending: boolean;
  refilling: boolean;
  session: CredentialSession | undefined;
}): ReactNode {
  const lines = credentialSessionLines(session, agents, isError || isPending);
  if (lines.length === 0) {
    return <span className={textMutedOnCanvas}>No session named.</span>;
  }
  return (
    <>
      {lines.map((line) => (
        <CredentialSessionLineText key={line.source ?? line.id} line={line} refilling={refilling} />
      ))}
    </>
  );
}
