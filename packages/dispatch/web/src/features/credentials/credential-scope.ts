import type { CredentialPendingRow } from "../../api/types";
import { useAgentStates } from "../refs/agent-registry";

/** Only the session identities the displayed credential rows carry, including later answers. */
export function useCredentialAgentStates(requests: readonly CredentialPendingRow[]) {
  return useAgentStates({
    sessions: requests.flatMap((row) => [row.session?.enrollment, row.session?.request]),
  });
}
