import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { CredentialSession } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import type { AgentList } from "../refs/agent-registry";
import {
  type CredentialSessionLine,
  type CredentialSessionRow,
  type CredentialSessionSource,
  credentialSessionLines,
} from "./logic/session";

// Only the enrollment line carries a preamble: when both ids are shown, it says which one the
// broker verified. The request's line is the request's session as written, with no preamble.
const SOURCE_PREFIX: Record<CredentialSessionSource, string> = {
  enrollment: "The session that enrolled: ",
  request: "",
};

/** The words after the name: where it runs, or that it isn't running or couldn't be checked
 *  (and why, when the agent list is refilling). */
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

/**
 * One id: the agent, with its running state and its live link, then its full id, then where it
 * runs while the agents list lists it, or in words that it isn't running or couldn't be
 * checked, and why when the agent list is refilling. A request's id is an unsigned claim
 * (`session.ts`), and an unlisted id's name is its short form `session:<8>…`, which a forged id
 * (or any session started in the same minute) shares; so the person approving reads the whole
 * id, and the state in words rather than only the mark's ring. The full id breaks anywhere, so
 * it never widens the Inbox row that holds it.
 */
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

/**
 * The credential request's session, as the Inbox's pending-requests row renders it
 * (`CredentialRequestsSection.tsx`, the one caller: a machine login carries no session id, so the
 * machine page's facts show none). Each id is an `AgentName` and its full id, and a line says in
 * words when its session isn't running or could not be checked, and why when the agent list is
 * refilling. Takes the registry's list (its rows, their loading/error state, and its word on a
 * session it does not list) as a prop rather than reading it itself: the Inbox renders one of
 * these per pending row and reads the states of every row's sessions once, in its page-level
 * `useAgentStates` call, and that one read decides every line's status, so the words follow the
 * same read as each name's mark. Renders bare text/links, no wrapping element: the call site
 * supplies its own layout.
 */
export function CredentialSessionLines({
  list,
  session,
}: {
  list: Pick<
    AgentList<CredentialSessionRow>,
    "absent" | "agents" | "isError" | "isPending" | "refilling"
  >;
  session: CredentialSession | undefined;
}): ReactNode {
  const lines = credentialSessionLines(session, list, list.isError || list.isPending);
  if (lines.length === 0) {
    return <span className={textMutedOnCanvas}>No session named.</span>;
  }
  return (
    <>
      {lines.map((line) => (
        <CredentialSessionLineText
          key={line.source ?? line.id}
          line={line}
          refilling={list.refilling}
        />
      ))}
    </>
  );
}
