import type { CredentialSession } from "@legion/contracts";
import type { ReactNode } from "react";
import { AGENT_LIST_REFILLING } from "../../api/client";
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
  request: "",
};

function statusText(
  line: CredentialSessionLine,
  absenceUnknown: boolean | undefined,
  refilling: boolean
): string {
  const unchecked = ` · couldn't check whether ${line.id} is running.`;
  switch (line.status.kind) {
    case "running":
      return ` · ${line.id} · ${line.status.place.dir} · ${line.status.place.machineId}`;
    case "not-running":
      return absenceUnknown === true ? unchecked : ` · ${line.id} isn't running.`;
    case "unknown":
      return refilling ? `${unchecked} ${AGENT_LIST_REFILLING}` : unchecked;
  }
}

function CredentialSessionLineText({
  absenceUnknown,
  line,
  refilling,
}: {
  absenceUnknown: boolean | undefined;
  line: CredentialSessionLine;
  refilling: boolean;
}): ReactNode {
  return (
    <span className={`${textMutedOnCanvas} [overflow-wrap:anywhere]`}>
      {line.source === null ? "" : SOURCE_PREFIX[line.source]}
      <AgentName sessionId={line.id} storedTitle={undefined} />
      {statusText(line, absenceUnknown, refilling)}
    </span>
  );
}

export function CredentialSessionLines({
  absenceUnknown,
  agents,
  isError,
  isPending,
  refilling,
  session,
}: {
  absenceUnknown: boolean | undefined;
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
        <CredentialSessionLineText
          absenceUnknown={absenceUnknown}
          key={line.source ?? line.id}
          line={line}
          refilling={refilling}
        />
      ))}
    </>
  );
}
